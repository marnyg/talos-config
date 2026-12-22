package issuer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/marnyg/sap/protocol/cert"
)

// Presentation is how a member becomes witnessed without the relay
// (ADR-0056). The relay admits witnessed members (relayadmit.go), and a
// member is witnessed when it beats, over the relay: one that slept
// through a fresh hub's cold window could do neither. So it shows the
// hub, over the HTTPS it already fetches the hub's record with, what its
// beat would have shown: its member cert, the speak-as that vouches for
// the cert's issuer, and that it holds the key.
//
// Sig is over presentationMsg. It names the hub, whose key lives exactly
// as long as the cache this fills, so a replay at the same hub changes
// nothing and one at another hub does not verify; no clock is involved.
// Without it anyone who has seen a member cert (every member has, in the
// name map) could present it.
type Presentation struct {
	Bundle json.RawMessage `json:"bundle"` // cert.Bundle: member + speak_as, no grants
	Sig    []byte          `json:"sig"`
}

// ErrPresentation: the presentation proves no membership here.
var ErrPresentation = errors.New("issuer: presentation refused")

func presentationMsg(hub, member cert.ActorID) []byte {
	return []byte("talos-mesh/present/v1\n" + string(hub) + "\n" + string(member) + "\n")
}

// EncodePresentation is the member's side: s holds the key k.Member
// names, hub is the hubkey the well-known record speaks for now.
func EncodePresentation(k Kit, hub cert.ActorID, s cert.Signer) ([]byte, error) {
	b, err := cert.EncodeBundle(cert.Bundle{Member: k.Member, SpeakAs: []cert.Cert{k.SpeakAs}})
	if err != nil {
		return nil, fmt.Errorf("issuer: presentation: %w", err)
	}
	sig, err := s.Sign(presentationMsg(hub, s.ActorID()))
	if err != nil {
		return nil, fmt.Errorf("issuer: presentation: %w", err)
	}
	return json.Marshal(Presentation{Bundle: b, Sig: sig})
}

// Present witnesses the member raw proves, by #bundle's own rules: this
// Issuer is serving, the member is off the blocklist, and its cert is
// live and issued by a hot key of the wallet held here. It returns
// nothing but the verdict; the member still beats for its grants.
func (i *Issuer) Present(raw []byte) error {
	if err := i.Serving(); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p Presentation
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("%w: %v", ErrPresentation, err)
	}
	b, err := cert.DecodeBundle(p.Bundle)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPresentation, err)
	}
	id := cert.ActorID(b.Member.Aud)
	if sch, err := id.Scheme(); err != nil || sch != "ed:" {
		return fmt.Errorf("%w: %w", ErrPresentation, ErrNodeID)
	}
	if err := cert.VerifyBytes(id, presentationMsg(i.ID(), id), p.Sig); err != nil {
		return fmt.Errorf("%w: %v", ErrPresentation, err)
	}
	if err := i.blocked(id); err != nil {
		return err
	}
	if err := i.checkMember(b.Member, id, b.SpeakAs, i.now()); err != nil {
		return err
	}
	i.witness(b.Member)
	return nil
}
