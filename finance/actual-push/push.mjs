// actual-push: the bank record's ledger into Actual Budget (task
// talos-config-ors6). Reads booked rows from the finance read side
// and adds to one budget file what it does not hold yet, through
// Actual's own library (@actual-app/api, pinned to the server's
// version: it IS a copy of the app, and the two must agree).
//
// What it does to the budget, and nothing else:
//   - one account per bank account, found again by a marker row (the
//     starting balance, imported_id `finance:start:<bank name>`), so
//     renaming an account in Actual does not make a second one;
//   - one group of categories named after the bank's;
//   - each booked row once. A row is known by the bank's reference
//     (imported_id `sb1:<ref>`), deleted rows included: what the owner
//     changes or deletes in Actual stays changed or deleted.
//   - a payment between two of the owner's own accounts as ONE
//     transfer, not as money out of one and into the other.
// It never edits or removes a row it did not create in the same run,
// with one exception: a row that turns out to be the first half of a
// transfer gets its payee set to the other account.
//
// Pure functions first (plan, pairs), the part that talks to Actual
// after; main() at the bottom is only wiring.

export const START = 'finance:start:';
export const REF = 'sb1:';
export const GROUP = 'Bank';
const DAY = 86400e3;

// settle waits for a change to show. It is needed after
// api.updateTransaction and api.deleteTransaction, and only there: in
// @actual-app/api 26.10.0 those two return before the change is made
// (their handlers call the batch update and do not await it), and a
// call made straight after one of them races with it — the next
// addTransactions was seen to skip making a transfer.
export async function settle(check, what) {
  for (let n = 0; n < 500; n++) {
    const v = await check();
    if (v) return v;
    await new Promise((r) => setTimeout(r, 10));
  }
  throw new Error(`Actual did not ${what} within 5 s`);
}

export const cents = (amount) => Math.round(amount * 100);
const days = (a, b) => Math.abs(Date.parse(a) - Date.parse(b)) / DAY;

// An incoming row that can be the far end of a transfer between the
// owner's accounts: a payment received on the credit card, or what the
// bank itself calls a transfer.
export function looksLikeTransferIn(row) {
  if (row.amount <= 0) return false;
  return row.account_type === 'CREDITCARD' ? row.type === 'Innbetaling' : /overf/i.test(row.type);
}

// pairs finds transfers: an outgoing row in one account and an
// incoming one of the same size in another, at most `gap` days apart,
// where the incoming one looks like a transfer. Closest days first;
// each row is in at most one pair. Returns [[out, in], ...].
export function pairs(rows, gap = 3) {
  const outs = new Map();
  for (const r of rows) {
    if (r.amount < 0) {
      const k = -cents(r.amount);
      if (!outs.has(k)) outs.set(k, []);
      outs.get(k).push(r);
    }
  }
  const candidates = [];
  for (const i of rows) {
    if (!looksLikeTransferIn(i)) continue;
    for (const o of outs.get(cents(i.amount)) ?? []) {
      const d = days(o.date, i.date);
      if (o.account !== i.account && d <= gap) candidates.push([d, o, i]);
    }
  }
  candidates.sort((a, b) => a[0] - b[0] || a[1].date.localeCompare(b[1].date) || a[1].ref.localeCompare(b[1].ref));
  const used = new Set();
  const found = [];
  for (const [, o, i] of candidates) {
    if (used.has(o.ref) || used.has(i.ref)) continue;
    used.add(o.ref);
    used.add(i.ref);
    found.push([o, i]);
  }
  return found;
}

// The bank's category for a row, as the name of an Actual category:
// null when the bank had none, 'Income' for what it calls income.
export function categoryName(row) {
  if (!row.category_code || row.category_code === 'ukategorisert') return null;
  if (row.category_code === 'innskudd') return 'Income';
  return row.category;
}

function toActual(row) {
  return {
    date: row.date,
    amount: cents(row.amount),
    payee_name: row.counterparty || row.text || row.description || row.type,
    imported_payee: row.description || row.text,
    notes: row.message || undefined,
    imported_id: REF + row.ref,
    cleared: true,
  };
}

// push brings the budget that `api` has open up to date with the
// ledger. rows: the read side's /v1/transactions; accounts: its
// /v1/accounts. Returns counts, never amounts.
export async function push(api, { rows, accounts, since, onBudget = ['USER', 'CREDITCARD'], log = () => {} }) {
  const q = api.q;
  const query = async (qq) => (await api.runQuery(qq)).data;
  rows = rows.filter((r) => r.status === 'booked' && r.ref && r.date >= since);

  // --- what the budget already has ------------------------------------
  // Every imported_id ever used, deleted rows too: the owner deleting a
  // row in Actual is a decision, not a gap to fill.
  const known = new Map();
  for (const t of await query(q('transactions').withDead().filter({ imported_id: { $ne: null } })
    .select(['id', 'imported_id', 'account', 'tombstone', 'transfer_id', 'is_parent', 'is_child']))) {
    if (!known.has(t.imported_id) || !t.tombstone) known.set(t.imported_id, t);
  }

  // --- accounts ---------------------------------------------------------
  const acct = new Map(); // bank account name → Actual account id
  const created = [];
  const dayBefore = new Date(Date.parse(since) - DAY).toISOString().slice(0, 10);
  const startCat = (await api.getCategories()).find((c) => c.name === 'Starting Balances');
  for (const a of accounts) {
    const marker = known.get(START + a.account);
    if (marker) {
      acct.set(a.account, marker.account);
      continue;
    }
    if (!a.listed) continue;
    const off = !onBudget.includes(a.type);
    const id = await api.createAccount({ name: a.type === 'CREDITCARD' ? 'Kredittkort' : a.account, offbudget: off }, 0);
    acct.set(a.account, id);
    created.push(a.account);
    // What the account held the day before `since`: what it holds now
    // less everything booked from then on. Wrong by whatever is booked
    // at the bank but not yet in the ledger; the check below says so.
    const sum = rows.filter((r) => r.account === a.account).reduce((s, r) => s + cents(r.amount), 0);
    await api.addTransactions(id, [{
      date: dayBefore, amount: cents(a.balance ?? 0) - sum, payee_name: 'Starting Balance',
      category: off ? undefined : startCat?.id, imported_id: START + a.account, cleared: true,
      notes: `Balance before ${since}, worked out from the bank's balance.`,
    }]);
  }
  const offBudget = new Set((await api.getAccounts()).filter((a) => a.offbudget).map((a) => a.id));

  // --- categories -------------------------------------------------------
  const cats = new Map((await api.getCategories()).map((c) => [c.name, c.id]));
  const wanted = [...new Set(rows.map(categoryName).filter((n) => n && !cats.has(n)))].sort();
  const group = async () => (await api.getCategoryGroups()).find((g) => g.name === GROUP)?.id ?? api.createCategoryGroup({ name: GROUP });
  for (const name of wanted) cats.set(name, await api.createCategory({ name, group_id: await group() }));

  // --- transfers --------------------------------------------------------
  const transferPayee = new Map((await api.getPayees()).filter((p) => p.transfer_acct).map((p) => [p.transfer_acct, p.id]));
  const stats = { accounts: created.length, added: 0, transfers: 0, joined: 0, skipped: 0 };
  const paired = new Set();
  for (const [o, i] of pairs(rows.filter((r) => acct.has(r.account)))) {
    const haveOut = known.get(REF + o.ref), haveIn = known.get(REF + i.ref);
    const from = acct.get(o.account), to = acct.get(i.account);
    if (haveIn || !transferPayee.has(to)) continue; // settled already (or left as two rows on purpose by the owner)
    paired.add(o.ref).add(i.ref);
    if (haveOut?.tombstone || haveOut?.transfer_id || haveOut?.is_parent || haveOut?.is_child) {
      // The owner deleted, split or re-pointed the first half: not ours
      // to rearrange. The second half is left out rather than counted twice.
      stats.skipped++;
      continue;
    }
    // Between an on-budget and an off-budget account the money leaves
    // (or returns to) the budget, and Actual wants a category for that.
    const fields = { payee: transferPayee.get(to) };
    if (offBudget.has(from) !== offBudget.has(to)) {
      if (!cats.has('Savings')) cats.set('Savings', await api.createCategory({ name: 'Savings', group_id: await group() }));
      fields.category = cats.get('Savings');
    }
    if (haveOut) {
      // The outgoing half arrived on an earlier run as an ordinary row.
      await api.updateTransaction(haveOut.id, fields);
      stats.joined++;
    } else {
      // By payee id, with no payee_name beside it: a name, even an
      // undefined one, makes the library look the payee up by name.
      const { payee_name: _, ...half } = toActual(o);
      await api.addTransactions(from, [{ ...half, ...fields }], { runTransfers: true });
      stats.transfers++;
    }
    // Actual makes the other half itself; give it the bank's reference so
    // the incoming row is known and never added beside it.
    const one = async (filter, select) => (await query(q('transactions').filter(filter).select(select)))[0];
    const out = await settle(async () => {
      const t = await one({ imported_id: REF + o.ref }, ['id', 'transfer_id']);
      return t?.transfer_id && t;
    }, 'make the other half of a transfer');
    await api.updateTransaction(out.transfer_id, { imported_id: REF + i.ref, cleared: true });
    await settle(async () => (await one({ id: out.transfer_id }, ['imported_id']))?.imported_id === REF + i.ref,
      "put the bank's reference on the other half of a transfer");
    known.set(REF + o.ref, out).set(REF + i.ref, { id: out.transfer_id });
  }

  // --- everything else --------------------------------------------------
  // importTransactions runs the owner's rules (a rule's category wins
  // over the bank's) and merges with a row the owner typed in by hand.
  for (const [name, id] of acct) {
    const fresh = rows.filter((r) => r.account === name && !paired.has(r.ref) && !known.has(REF + r.ref));
    if (!fresh.length) continue;
    const res = await api.importTransactions(id, fresh.map((r) => ({ ...toActual(r), category: cats.get(categoryName(r)) })));
    if (res.errors?.length) throw new Error(`import into an account failed: ${res.errors.map((e) => e.message).join('; ')}`);
    stats.added += fresh.length;
    log(`${fresh.length} rows into account ${[...acct.keys()].indexOf(name)}: ${res.added?.length ?? 0} new, ${res.updated?.length ?? 0} merged with existing`);
  }

  // --- the check --------------------------------------------------------
  // Actual's cleared balance against the bank's own. Not equal does not
  // have to be a fault (the owner may have deleted a row); it is said.
  stats.balanced = 0;
  stats.unbalanced = 0;
  for (const a of accounts) {
    if (!acct.has(a.account) || a.balance == null) continue;
    (await api.getAccountBalance(acct.get(a.account))) === cents(a.balance) ? stats.balanced++ : stats.unbalanced++;
  }
  return stats;
}

async function main() {
  const fs = await import('node:fs');
  const api = await import('@actual-app/api');
  const env = (k, d) => process.env[k] ?? d ?? (() => { throw new Error(`${k} is not set`); })();
  const read = (k) => fs.readFileSync(env(k), 'utf8').trim();
  const finance = env('FINANCE_URL', 'http://finance-read.finance.svc:8081');
  const get = async (path) => {
    const r = await fetch(finance + path, { headers: { Authorization: `Bearer ${read('FINANCE_TOKEN_FILE')}` } });
    if (!r.ok) throw new Error(`${path}: HTTP ${r.status}`);
    return r.json();
  };
  const since = env('SINCE');
  const [rows, accounts] = [await get(`/v1/transactions?from=${since}`), await get('/v1/accounts')];
  if (!rows.length) throw new Error('the ledger is empty: nothing is pushed from an empty ledger');

  const quiet = console.log; // the library logs its sync chatter here
  console.log = () => {};
  const dataDir = env('DATA_DIR', '/tmp/actual');
  fs.mkdirSync(dataDir, { recursive: true }); // the library wants it to exist
  await api.init({ dataDir, serverURL: env('ACTUAL_URL', 'http://actual.actual.svc:5006'), password: read('ACTUAL_PASSWORD_FILE') });
  try {
    await api.downloadBudget(env('ACTUAL_SYNC_ID'));
    const stats = await push(api, { rows, accounts, since, log: (m) => quiet(m) });
    await api.sync();
    quiet(`pushed: ${JSON.stringify(stats)}`);
  } finally {
    await api.shutdown();
    console.log = quiet;
  }
}

if (import.meta.url === `file://${process.argv[1]}`) {
  main().catch((e) => { console.error('actual-push:', e.message); process.exit(1); });
}
