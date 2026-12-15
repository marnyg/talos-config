package web

import (
	"strings"
	"testing"
)

// A decision's answer is the button that was pressed (name="choice").
// FormData leaves a disabled submitter out, so app.js must read the
// form before it disables the buttons: with the order reversed every
// Approve arrived without a choice and was refused (2026-12-16, the
// owner's first click). No browser runs in these tests, so the order
// in the source is what is checked.
func TestAppJSReadsTheFormBeforeDisablingItsButtons(t *testing.T) {
	b, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	read := strings.Index(src, "new FormData(form, e.submitter)")
	disable := strings.Index(src, "b.disabled = true")
	if read < 0 || disable < 0 {
		t.Fatalf("app.js no longer has the two statements this test orders (read %d, disable %d)", read, disable)
	}
	if read > disable {
		t.Fatal("app.js disables the buttons before reading the form: the pressed button's value is lost")
	}
}
