package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func TestCommands(t *testing.T) {
	cases := []struct {
		args     []string
		code     int
		inStdout string
		inStderr string
	}{
		{[]string{"version"}, 0, "mk-admin ", ""},
		{[]string{"help"}, 0, "mk-admin version", ""},
		{[]string{"--help"}, 0, "mk-admin help", ""},
		{nil, 2, "", "mk-admin version"},
		{[]string{"reindex"}, 2, "", `unknown command "reindex"`},
		{[]string{"version", "extra"}, 2, "", `unexpected argument "extra"`},
		{[]string{"parse"}, 2, "", "give one message file"},
		{[]string{"parse", "a", "b"}, 2, "", "give one message file"},
		{[]string{"parse", filepath.Join(os.TempDir(), "mailkern-no-such-message.eml")}, 1, "", "mk-admin parse:"},
	}
	for _, c := range cases {
		var out, errOut bytes.Buffer
		code := run(c.args, strings.NewReader(""), &out, &errOut)
		if code != c.code || !strings.Contains(out.String(), c.inStdout) || !strings.Contains(errOut.String(), c.inStderr) {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", c.args, code, out.String(), errOut.String())
		}
	}
}

// The help lists only commands that exist: no command is announced before it is built. A command listed with
// an argument (FILE) asks for it rather than being unknown.
func TestHelpListsOnlyWhatExists(t *testing.T) {
	t.Chdir(t.TempDir()) // dev-cert writes into var/dev-tls of the working directory
	var out bytes.Buffer
	run([]string{"help"}, nil, &out, &bytes.Buffer{})
	for _, line := range strings.Split(out.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "mk-admin" || strings.HasSuffix(fields[1], ":") {
			continue
		}
		// an argument is written in capitals (FILE); the words of a description are not
		takesArgument := len(fields) > 2 && fields[2] == strings.ToUpper(fields[2]) && fields[2] != strings.ToLower(fields[2])
		// a command with options ([-store DIR]) works on real data by default (backup reads the store at its
		// default place), so it is asked for its help only and must be known
		optionsOnly := len(fields) > 2 && strings.HasPrefix(fields[2], "[")
		args := []string{fields[1]}
		if optionsOnly {
			args = append(args, "-h")
		}
		var errOut bytes.Buffer
		code := run(args, strings.NewReader("mailkern-test-password\n"), &bytes.Buffer{}, &errOut)
		switch {
		case takesArgument && (code != 2 || strings.Contains(errOut.String(), "unknown command")):
			t.Fatalf("help lists %q with an argument; without it the exit is %d: %s", fields[1], code, errOut.String())
		case optionsOnly && strings.Contains(errOut.String(), "unknown command"):
			t.Fatalf("help lists %q, which is unknown", fields[1])
		case !takesArgument && !optionsOnly && code != 0:
			t.Fatalf("help lists %q, which exits %d", fields[1], code)
		}
	}
}

// hash-password reads the password from standard input, prints only its hash, and the hash verifies.
func TestHashPassword(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"hash-password"}, strings.NewReader("mailkern-secret-1\r\n"), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	h := strings.TrimSpace(out.String())
	if ok, err := passhash.Verify("mailkern-secret-1", h); !ok || err != nil || strings.Contains(out.String()+errOut.String(), "mailkern-secret-1") {
		t.Fatalf("%q %v %v", out.String(), ok, err)
	}
	for _, in := range []string{"", "\n", strings.Repeat("x", passhash.MaxPassword+1)} {
		out.Reset()
		errOut.Reset()
		if code := run([]string{"hash-password"}, strings.NewReader(in), &out, &errOut); code != 1 || out.Len() != 0 {
			t.Fatalf("%d bytes: exit %d, %q", len(in), code, out.String())
		}
	}
	// a password of exactly the limit is taken
	out.Reset()
	if code := run([]string{"hash-password"}, strings.NewReader(strings.Repeat("x", passhash.MaxPassword)), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

func TestNewIDAndCheckMailboxes(t *testing.T) {
	var out bytes.Buffer
	run([]string{"new-id"}, nil, &out, &bytes.Buffer{})
	id := strings.TrimSpace(out.String())
	if !store.ValidStoreID(id) || id[14] != '4' {
		t.Fatalf("id %q", id)
	}
	h, _ := passhash.PBKDF2{Iterations: 100_000}.Hash("pw")
	file := filepath.Join(t.TempDir(), "mailkern-mailboxes.json")
	body := `{"version":1,"mailboxes":[{"address":"one@example.com","tenant":"` + id + `","mailbox":"00000000-0000-4000-8000-000000000001","password_hash":"` + h + `"}]}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	var errOut bytes.Buffer
	if code := run([]string{"check-mailboxes", file}, nil, &out, &errOut); code != 0 || out.String() != "ok: 1 mailboxes in 1 domains: example.com\n" {
		t.Fatalf("exit %d: %q %q", code, out.String(), errOut.String())
	}
	if err := os.WriteFile(file, []byte(strings.Replace(body, h, "plaintext-password", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run([]string{"check-mailboxes", file}, nil, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "not a password hash") || strings.Contains(errOut.String(), "plaintext-password") {
		t.Fatalf("exit %d: %q", code, errOut.String())
	}
}

func TestParse(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "mailkern-good.eml")
	msg := "From: Example Shop <orders@example.org>\r\nSubject: Hello\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\ntext\r\n--b\r\nContent-Type: text/html\r\n\r\n<p>html</p>\r\n--b--\r\n"
	if err := os.WriteFile(good, []byte(msg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"parse", good}, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var desc struct {
		Subject struct{ Decoded string }
		Parts   []struct {
			Kind        string
			ContentType struct{ Type, Subtype string } `json:"content_type"`
		}
		Defects []any
	}
	if err := json.Unmarshal(out.Bytes(), &desc); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if desc.Subject.Decoded != "Hello" || len(desc.Parts) != 3 || desc.Parts[2].ContentType.Subtype != "html" || desc.Defects == nil || len(desc.Defects) != 0 {
		t.Fatalf("%s", out.String())
	}

	refused := filepath.Join(dir, "mailkern-refused.eml")
	if err := os.WriteFile(refused, []byte("Subject: a\x00b\r\n\r\nx\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"parse", refused}, nil, &out, &errOut); code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "refused: nul_in_header in part 0 at byte 0 (the SMTP answer will be 554 5.6.0") {
		t.Fatalf("exit %d: %q %q", code, out.String(), errOut.String())
	}
}
