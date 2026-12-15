package model

// KindDoc describes a sensor or effector kind built into the binary:
// what git allows the system to read and to do (invariant 4). Each
// kind's package exports one next to its Kind constant, and that is
// the one place it is written: cmd/homeostat hands the same values to
// the chat (what the model may bind a drafted loop to) and the web
// (the Integrity page).
type KindDoc struct {
	Name string `json:"name"`
	// Doc is one line on what the kind does.
	Doc string `json:"doc,omitempty"`
	// Params maps each param to what it means. A credential param
	// takes a secret NAME, never a value.
	Params map[string]string `json:"params,omitempty"`
	// Actuates is false for an effector that only tells the human, and
	// for every sensor.
	Actuates bool `json:"actuates,omitempty"`
}
