package issuer

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/marnyg/sap/protocol/cert"
)

func TestPresent(t *testing.T) {
	clk := newClock()
	w := newWallet(t)
	old := newIssuer(t, clk, nil)
	w.unseal(t, old)
	node, other, blocked := newNode(t), newNode(t), newNode(t)
	mint := func(iss *Issuer, s cert.EdSigner) Kit {
		t.Helper()
		k, err := iss.Mint(s.ActorID(), "laptop", []string{"admins"})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	kit := mint(old, node)
	kitBlocked := mint(old, blocked)

	// The hub after a deploy: another key, the same wallet, an empty map.
	hub := newIssuer(t, clk, nil)
	hub.Policy = filePolicy(t, testRecipe, blocked.ActorID())
	enc := func(k Kit, at cert.ActorID, s cert.Signer) []byte {
		t.Helper()
		raw, err := EncodePresentation(k, at, s)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	good := enc(kit, hub.ID(), node)
	if err := hub.Present(good); !errors.Is(err, ErrSealed) {
		t.Fatalf("sealed: %v", err)
	}
	w.unseal(t, hub)

	stranger := newWallet(t)
	foreign := newIssuer(t, clk, nil)
	stranger.unseal(t, foreign)

	noSpeakAs := kit
	noSpeakAs.SpeakAs = mint(foreign, node).SpeakAs
	extra := append([]byte(`{"x":1,`), good[1:]...)
	for name, tc := range map[string]struct {
		raw  []byte
		want error
	}{
		"garbage":                        {[]byte("{"), ErrPresentation},
		"unknown field":                  {extra, ErrPresentation},
		"someone else's cert":            {enc(kit, hub.ID(), other), ErrPresentation},
		"signed for the hub before":      {enc(kit, old.ID(), node), ErrPresentation},
		"blocklisted":                    {enc(kitBlocked, hub.ID(), blocked), ErrBlocked},
		"another wallet's member":        {enc(mint(foreign, node), hub.ID(), node), ErrMember},
		"issuer nobody here vouches for": {enc(noSpeakAs, hub.ID(), node), ErrMember},
	} {
		if err := hub.Present(tc.raw); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if n := hub.NameMap(); len(n) != 0 {
		t.Fatalf("refusals reached the name map: %+v", n)
	}

	if err := hub.Present(good); err != nil {
		t.Fatalf("a member of the hub before: %v", err)
	}
	if n := hub.NameMap(); len(n) != 1 || n[0].Member.Aud != string(node.ActorID()) || n[0].Location != nil {
		t.Fatalf("name map: %+v", n)
	}

	clk.Advance(MemberTTL + Day)
	hub2 := newIssuer(t, clk, nil)
	w.unseal(t, hub2)
	if err := hub2.Present(enc(kit, hub2.ID(), node)); !errors.Is(err, ErrMember) {
		t.Errorf("expired member cert: %v", err)
	}
	var p Presentation
	if err := json.Unmarshal(good, &p); err != nil || len(p.Sig) == 0 {
		t.Errorf("wire: %+v %v", p, err)
	}
}
