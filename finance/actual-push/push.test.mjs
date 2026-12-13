// The pusher against a real copy of Actual (the library is the app),
// on a scratch budget that never leaves this machine: no server.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import * as api from '@actual-app/api';
import { push, pairs, settle, REF } from './push.mjs';

const row = (account, account_type, ref, date, amount, type, category_code, category, text) => ({
  account, account_type, ref, date, amount, type, category_code, category, text,
  description: text.toUpperCase(), counterparty: '', message: '', status: 'booked',
});
const U = (...a) => row('Brukskonto', 'USER', ...a);
const C = (...a) => row('**** 1234', 'CREDITCARD', ...a);
const S = (...a) => row('Spar', 'SAVING', ...a);
const OWN = 'Overførsel mellom egne kontoer i MobilBank, forfall i dag';

const ledger = () => [
  { ...U('', '2024-03-05', -45, 'VISA Varekjøp', 'kafe_og_restaurant', 'Kafe og restaurant', 'Kaffe'), status: 'pending' },
  U('a5', '2024-02-12', -50, 'Straksbetaling', 'ukategorisert', 'Ukategorisert', 'Vipps'),
  U('a4', '2024-02-10', -1000, 'Overføring', 'diverse', 'Diverse', 'Til sparing'),
  U('a3', '2024-02-01', -500, 'Betaling med KID', 'diverse', 'Diverse', 'Kredittkort'),
  U('a2', '2024-01-27', -120.5, 'VISA Varekjøp', 'dagligvarer', 'Dagligvarer', 'Kiwi'),
  U('a1', '2024-01-25', 30000, 'Lønn', 'innskudd', 'Inntekter', 'Arbeidsgiver'),
  U('a0', '2023-12-30', -999, 'VISA Varekjøp', 'reise', 'Reise', 'Before the start'),
  C('c2', '2024-02-03', 500, 'Innbetaling', 'annet_lan_og_gjeld', 'Annet lån og gjeld', 'Innbetaling'),
  C('c1', '2024-01-20', -800, 'Kredittkort', 'reise', 'Reise', 'Fly'),
  S('s2', '2024-02-29', 12.34, 'Kreditrente', 'diverse', 'Diverse', 'Renter'),
  S('s1', '2024-02-10', 1000, OWN, 'diverse', 'Diverse', 'Fra brukskonto'),
];
const accounts = () => [
  { account: 'Brukskonto', type: 'USER', balance: 1000, listed: true },
  { account: '**** 1234', type: 'CREDITCARD', balance: -300, listed: true },
  { account: 'Spar', type: 'SAVING', balance: 5000, listed: true },
  { account: 'Avsluttet', type: 'SAVING', balance: 0, listed: false },
];

const all = async () => (await api.runQuery(api.q('transactions').select(['id', 'imported_id', 'amount', 'date', 'account.name', 'category.name', 'payee.name', 'transfer_id', 'cleared']))).data;
const byRef = async (ref) => (await all()).find((t) => t.imported_id === REF + ref);
const run = (rows, accts = accounts()) => push(api, { rows, accounts: accts, since: '2024-01-01' });

test('pairs: closest days first, a refund on the card is not a transfer', () => {
  const rows = [
    U('o1', '2024-02-01', -500, 'Betaling med KID', '', '', 'x'), U('o2', '2024-02-03', -500, 'Betaling med KID', '', '', 'x'),
    C('i1', '2024-02-03', 500, 'Innbetaling', '', '', 'x'),
    C('r1', '2024-02-01', 500, 'Kredittkort', '', '', 'refund'),
    U('o3', '2024-02-10', -70, 'Overføring', '', '', 'x'), S('i3', '2024-02-20', 70, OWN, '', '', 'x'),
    U('o4', '2024-02-10', -80, 'Overføring', '', '', 'x'), U('i4', '2024-02-10', 80, OWN, '', '', 'same account'),
  ];
  assert.deepEqual(pairs(rows).map(([o, i]) => o.ref + i.ref), ['o2i1']);
});

test('the ledger into a budget, and again, and after the owner and the bank have moved on', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'actual-push-'));
  t.after(async () => { await api.shutdown(); fs.rmSync(dir, { recursive: true, force: true }); });
  const say = console.log;
  console.log = () => {};
  t.after(() => { console.log = say; });
  await api.init({ dataDir: dir });
  await api.runImport('scratch', async () => {});
  await api.loadBudget((await api.getBudgets())[0].id);
  // What a new budget made in the app has and a scratch one has not.
  await api.createCategory({ name: 'Food', group_id: await api.createCategoryGroup({ name: 'Usual Expenses' }) });
  await api.createCategory({ name: 'Savings', group_id: await api.createCategoryGroup({ name: 'Investments and Savings' }) });

  await t.test('first run', async () => {
    const s = await run(ledger());
    assert.deepEqual(s, { accounts: 3, added: 5, transfers: 2, joined: 0, skipped: 0, balanced: 3, unbalanced: 0 });
    const accts = await api.getAccounts();
    assert.deepEqual(accts.map((a) => [a.name, !!a.offbudget]).sort(), [['Brukskonto', false], ['Kredittkort', false], ['Spar', true]]);
    const txs = await all();
    // 3 starting balances + 5 plain rows + 2 transfers of two halves each; nothing pending, nothing before the start.
    assert.equal(txs.length, 12);
    assert.equal((await byRef('a1'))['category.name'], 'Income');
    assert.equal((await byRef('a2'))['category.name'], 'Dagligvarer');
    assert.equal((await byRef('a5'))['category.name'], null);
    assert.equal((await byRef('c1'))['category.name'], 'Reise');
    // The card payment is one transfer between two on-budget accounts: no category, both halves known.
    const [pay, got] = [await byRef('a3'), await byRef('c2')];
    assert.equal(pay.transfer_id, got.id);
    assert.deepEqual([pay.amount, got.amount, got['account.name'], pay['category.name']], [-50000, 50000, 'Kredittkort', null]);
    // Money to savings leaves the budget: a transfer with a category.
    assert.equal((await byRef('a4'))['category.name'], 'Savings');
    assert.equal((await byRef('s1')).transfer_id, (await byRef('a4')).id);
    const groups = await api.getCategoryGroups();
    assert.deepEqual(groups.find((g) => g.name === 'Bank').categories.map((c) => c.name).sort(),
      ['Annet lån og gjeld', 'Dagligvarer', 'Diverse', 'Reise']);
  });

  await t.test('a second run adds nothing', async () => {
    const before = await all();
    const s = await run(ledger());
    assert.deepEqual([s.accounts, s.added, s.transfers, s.joined], [0, 0, 0, 0]);
    assert.deepEqual(await all(), before);
  });

  await t.test("the owner's edits, deletions and renames stand", async () => {
    const food = (await api.getCategories()).find((c) => c.name === 'Food');
    await api.updateTransaction((await byRef('a2')).id, { category: food.id });
    await settle(async () => (await byRef('a2'))['category.name'] === 'Food', 'recategorise');
    await api.deleteTransaction((await byRef('a5')).id);
    await settle(async () => !(await byRef('a5')), 'delete');
    const acct = (await api.getAccounts()).find((a) => a.name === 'Brukskonto');
    await api.updateAccount(acct.id, { name: 'Lønnskonto' });
    const s = await run(ledger());
    assert.deepEqual([s.accounts, s.added, s.transfers], [0, 0, 0]);
    assert.equal((await byRef('a2'))['category.name'], 'Food');
    assert.equal(await byRef('a5'), undefined);
    assert.equal((await api.getAccounts()).length, 3);
    assert.equal(s.unbalanced, 1); // the deleted row: said, not repaired
  });

  await t.test('a payment whose other half arrives a run later becomes one transfer', async () => {
    const first = [U('a6', '2024-03-01', -200, 'Betaling med KID', 'diverse', 'Diverse', 'Kredittkort'), ...ledger()];
    assert.equal((await run(first)).added, 1);
    assert.equal((await byRef('a6')).transfer_id, null);
    const n = (await all()).length;
    const s = await run([C('c3', '2024-03-02', 200, 'Innbetaling', 'annet_lan_og_gjeld', 'Annet lån og gjeld', 'Innbetaling'), ...first]);
    assert.deepEqual([s.added, s.transfers, s.joined], [0, 0, 1]);
    assert.equal((await all()).length, n + 1);
    assert.equal((await byRef('a6')).transfer_id, (await byRef('c3')).id);
    assert.equal((await byRef('c3')).amount, 20000);
    assert.equal((await run([C('c3', '2024-03-02', 200, 'Innbetaling', '', '', 'Innbetaling'), ...first])).joined, 0);
  });
});
