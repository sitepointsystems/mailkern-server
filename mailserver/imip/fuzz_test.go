package imip

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// FuzzRead: any message is read without a panic into an iTIP object, ErrNone or a refusal; an object read is
// valid, of a method applied, and the mail Build writes for it reads back as the same method from its sender.
func FuzzRead(f *testing.F) {
	f.Add(mail("org@example.org", "; method=REQUEST", object("REQUEST")))
	f.Add(mail("org@example.org", "", object("CANCEL", "RECURRENCE-ID:20261210T100000Z")))
	f.Add(mail("b@example.com", "", object("REPLY")))
	f.Add(crlf("From: org@example.org\nContent-Type: text/calendar\n\n") + object("REQUEST"))
	f.Fuzz(func(t *testing.T, msg string) {
		m, err := Read(strings.NewReader(msg), int64(len(msg)))
		var ref *Refusal
		switch {
		case err == nil:
		case errors.Is(err, ErrNone), errors.As(err, &ref):
			return
		default:
			t.Fatalf("an error other than ErrNone or a refusal: %v", err)
		}
		if ical.Validate(m.Calendar) != nil || m.Size > MaxObject {
			t.Fatal("an object read is not valid or too large")
		}
		switch m.Method {
		case MethodRequest, MethodCancel, MethodReply:
		default:
			t.Fatalf("method %q", m.Method)
		}
		if m.From == "" || !headerAddress(m.From) {
			return
		}
		out, err := Build(Outgoing{From: m.From, To: "b@example.com", Calendar: m.Calendar, Now: time.Unix(0, 0)})
		if err != nil {
			return // a value Encode refuses
		}
		back, err := Read(bytes.NewReader(out), int64(len(out)))
		if err != nil || back.Method != m.Method || back.From != m.From {
			t.Fatalf("the mail built does not read back: %+v %v", back, err)
		}
	})
}
