package main

import (
	"encoding/json"
	"io"
	"math"
	"sort"
	"strconv"
	"time"
)

// margin is how many days at the old end of a request are not trusted
// to be complete. The bank filters on the day a transaction was made
// and reports the day it was booked, so a row booked just inside a
// request's first days can be missing from it without being gone.
const margin = 14

// Tx is one row of the ledger, as the read side serves it.
type Tx struct {
	ID           string   `json:"id"`  // short hash of the observation this row comes from
	Ref          string   `json:"ref"` // the bank's nonUniqueId; empty on a pending row
	Date         string   `json:"date"`
	T            int64    `json:"t"` // Date's midnight, epoch ms: what a chart wants
	Account      string   `json:"account"`
	AccountType  string   `json:"account_type"`
	Amount       float64  `json:"amount"`
	Currency     string   `json:"currency"`
	Status       string   `json:"status"` // booked | pending
	Text         string   `json:"text"`   // the bank's cleaned description
	Description  string   `json:"description"`
	Type         string   `json:"type"`
	TypeCode     string   `json:"type_code"`
	Category     string   `json:"category"`
	CategoryCode string   `json:"category_code"`
	Subcategory  string   `json:"subcategory"`
	Recurring    bool     `json:"recurring"`
	Subscription bool     `json:"subscription"`
	Counterparty string   `json:"counterparty"`
	Message      string   `json:"message"`
	Foreign      *float64 `json:"foreign_amount"`
	MCC          string   `json:"mcc"`
	FirstSeen    string   `json:"first_seen"`

	account string // the bank's accountKey
	ore     int64  // Amount in øre, exact
	fetch   int    // which fetch put this row in the ledger, and where in
	pos     int    // it: the bank's order within a day
}

// Account is one account as last listed.
type Account struct {
	Account   string   `json:"account"`
	Type      string   `json:"type"`
	Balance   *float64 `json:"balance"`
	Available *float64 `json:"available"`
	Currency  string   `json:"currency"`
	AsOf      string   `json:"as_of"`
	Listed    bool     `json:"listed"` // in the bank's latest list

	key string
}

// Balance is one reading of an account's balance: the bank reports the
// current one only, so this series starts with the first capture.
type Balance struct {
	Time      string   `json:"time"`
	T         int64    `json:"t"`
	Account   string   `json:"account"`
	Balance   *float64 `json:"balance"`
	Available *float64 `json:"available"`
}

type category struct {
	Main      string `json:"main"`
	MainLabel string `json:"mainI18n"`
	SubLabel  string `json:"subI18n"`
	Conf      int    `json:"confidence"`
}

type classification struct {
	cat                     category
	recurring, subscription bool
}

// view is the ledger: every reading of the log, merged. Derived —
// built from the log at start, advanced as lines are appended, gone
// with the process.
//
// The rule that makes it the bank's ledger and not a pile of
// observations: a later request supersedes earlier ones for the days
// it covers. Applying a fetch removes the account's rows dated inside
// it (but for the margin at its old end) and puts back exactly what
// the bank returned. So a pending row lives until the next fetch, a
// row the bank re-keys or withdraws does not linger as a duplicate,
// and a booked row older than every later request stays as last seen.
type view struct {
	loc    *time.Location
	offset int64 // bytes of log.jsonl consumed

	obs      map[string]*Tx             // short hash → the row that observation is
	cls      map[string]*classification // short hash of the wrapped transaction
	clsByRef map[string]*classification // account, ref → the latest
	accounts map[string]*Account        // by accountKey
	bySum    map[string]string          // short hash of an account observation → accountKey
	balances []Balance
	ledger   map[string]map[string]*Tx // accountKey → row key → row
	lastTx   map[string]time.Time      // accountKey → last complete transactions fetch
	fetches  int
	lines    int
}

func newView(loc *time.Location) *view {
	return &view{
		loc: loc, obs: map[string]*Tx{}, cls: map[string]*classification{}, clsByRef: map[string]*classification{},
		accounts: map[string]*Account{}, bySum: map[string]string{}, ledger: map[string]map[string]*Tx{}, lastTx: map[string]time.Time{},
	}
}

// advance reads the lines appended since the last call and reports
// whether there were any. Only complete lines are consumed: the
// capturer may be mid-append.
func (v *view) advance(r io.ReadSeeker) (bool, error) {
	before := v.lines
	off, err := scanLog(r, v.offset, v.apply)
	v.offset = off
	return v.lines != before, err
}

func number(n json.Number) *float64 {
	f, err := n.Float64()
	if err != nil {
		return nil
	}
	return &f
}

func (v *view) apply(r Record) {
	v.lines++
	switch r.Kind {
	case kindAccount:
		var a struct {
			Name, Type, CurrencyCode  string
			Balance, AvailableBalance json.Number
		}
		if json.Unmarshal(r.Raw, &a) != nil {
			return
		}
		at := r.At.Format(time.RFC3339)
		acct := &Account{Account: a.Name, Type: a.Type, Balance: number(a.Balance), Available: number(a.AvailableBalance), Currency: a.CurrencyCode, AsOf: at, key: r.Account}
		if old := v.accounts[r.Account]; old != nil {
			acct.Listed = old.Listed
		}
		v.accounts[r.Account] = acct
		v.bySum[short(r.SHA256)] = r.Account
		v.balances = append(v.balances, Balance{Time: at, T: r.At.UnixMilli(), Account: a.Name, Balance: acct.Balance, Available: acct.Available})
	case kindTransaction:
		if t := v.parse(r.Raw); t != nil {
			t.ID, t.account, t.FirstSeen = short(r.SHA256), r.Account, r.At.Format(time.RFC3339)
			v.obs[t.ID] = t
		}
	case kindClassified:
		var c struct {
			Categories   []category
			Recurring    bool
			Subscription bool
			Transaction  json.RawMessage
		}
		if json.Unmarshal(r.Raw, &c) != nil || len(c.Categories) == 0 {
			return
		}
		best := c.Categories[0]
		for _, k := range c.Categories[1:] {
			if k.Conf > best.Conf {
				best = k
			}
		}
		cl := &classification{cat: best, recurring: c.Recurring, subscription: c.Subscription}
		// The wrapped transaction is the same object /transactions
		// returns, so it hashes to the observation it classifies.
		if sum, err := sumOf(kindTransaction, c.Transaction); err == nil {
			v.cls[short(sum)] = cl
		}
		if t := v.parse(c.Transaction); t != nil && t.Ref != "" && t.Status == "booked" {
			v.clsByRef[r.Account+"\x00"+t.Ref] = cl
		}
	case kindFetch:
		switch r.What {
		case "accounts":
			if r.Errors != nil {
				return
			}
			for _, a := range v.accounts {
				a.Listed = false
			}
			for _, s := range r.Seq {
				if a := v.accounts[v.bySum[s]]; a != nil {
					a.Listed = true
				}
			}
		case "transactions":
			v.fetch(r)
		}
	}
}

func (v *view) parse(raw json.RawMessage) *Tx {
	var t struct {
		NonUniqueID, CurrencyCode, Description, CleanedDescription, TypeCode, TypeText string
		BookingStatus, RemoteAccountName, KidOrMessage, Mcc                            string
		Date                                                                           *int64
		Amount, CurrencyAmount                                                         json.Number
	}
	if json.Unmarshal(raw, &t) != nil || t.Date == nil {
		return nil
	}
	amount, err := t.Amount.Float64()
	if err != nil {
		return nil
	}
	tx := &Tx{
		Date: time.UnixMilli(*t.Date).In(v.loc).Format(dateLayout), T: *t.Date,
		Currency: t.CurrencyCode, Status: "booked", Text: t.CleanedDescription, Description: t.Description,
		Type: t.TypeText, TypeCode: t.TypeCode, Counterparty: t.RemoteAccountName, Message: t.KidOrMessage,
		Foreign: number(t.CurrencyAmount), MCC: t.Mcc,
		ore: int64(math.Round(amount * 100)),
	}
	tx.Amount = float64(tx.ore) / 100
	if t.BookingStatus == "PENDING" {
		// A pending row has no reference of its own: the bank gives
		// every one of them the same nonUniqueId.
		tx.Status = "pending"
	} else {
		tx.Ref = t.NonUniqueID
	}
	return tx
}

func (v *view) fetch(r Record) {
	v.fetches++
	rows := v.ledger[r.Account]
	if rows == nil {
		rows = map[string]*Tx{}
		v.ledger[r.Account] = rows
	}
	complete := r.Errors == nil
	cut := r.From
	if d, err := time.Parse(dateLayout, r.From); err == nil {
		cut = d.AddDate(0, 0, margin).Format(dateLayout)
	}
	if complete {
		for k, t := range rows {
			if t.Date >= cut && t.Date <= r.To {
				delete(rows, k)
			}
		}
		v.lastTx[r.Account] = r.At
	}
	dup := map[string]int{}
	for i, s := range r.Seq {
		o := v.obs[s]
		if o == nil {
			continue
		}
		t := *o
		t.fetch, t.pos = v.fetches, i
		key := "b:" + t.Ref
		switch {
		case t.Status == "pending":
			// Pending rows come only from a complete fetch, and only
			// where the next one will replace them.
			if !complete || t.Date < cut {
				continue
			}
			dup[s]++
			// Two identical purchases the same day are two rows.
			key = "p:" + s + "#" + strconv.Itoa(dup[s])
		case t.Ref == "":
			key = "h:" + s
		}
		rows[key] = &t
	}
}

// snapshot is one immutable reading of the view, sorted for serving.
type snapshot struct {
	Txs      []Tx
	Accounts []Account
	Balances []Balance
	Observed int
	Lines    int
	// LastTx is when the least recently read of the listed accounts
	// was last read completely: nil before any account is listed, the
	// zero time while one of them has never been read.
	LastTx *time.Time
	Built  time.Time
}

func (v *view) snapshot() *snapshot {
	s := &snapshot{Observed: len(v.obs), Lines: v.lines, Balances: append([]Balance(nil), v.balances...), Built: time.Now()}
	for key, rows := range v.ledger {
		a := v.accounts[key]
		for _, t := range rows {
			t := *t
			if a != nil {
				t.Account, t.AccountType = a.Account, a.Type
			}
			cl := v.cls[t.ID]
			if cl == nil && t.Ref != "" {
				cl = v.clsByRef[key+"\x00"+t.Ref]
			}
			if cl != nil {
				t.Category, t.CategoryCode, t.Subcategory = cl.cat.MainLabel, cl.cat.Main, cl.cat.SubLabel
				t.Recurring, t.Subscription = cl.recurring, cl.subscription
			}
			s.Txs = append(s.Txs, t)
		}
	}
	sort.Slice(s.Txs, func(i, j int) bool {
		a, b := &s.Txs[i], &s.Txs[j]
		switch {
		case a.Date != b.Date:
			return a.Date > b.Date
		case a.account != b.account:
			return a.account < b.account
		case a.fetch != b.fetch:
			return a.fetch > b.fetch
		}
		return a.pos < b.pos
	})
	for key, a := range v.accounts {
		s.Accounts = append(s.Accounts, *a)
		if t := v.lastTx[key]; a.Listed && (s.LastTx == nil || t.Before(*s.LastTx)) {
			s.LastTx = &t
		}
	}
	sort.Slice(s.Accounts, func(i, j int) bool { return s.Accounts[i].Account < s.Accounts[j].Account })
	return s
}
