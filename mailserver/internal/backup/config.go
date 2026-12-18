// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
)

// The target types.
const (
	TypeLocal  = "local"
	TypeWebDAV = "webdav"
	TypeS3     = "s3"
)

// TargetConfig is one target as JSON: what the control plane hands mk-mail for a run (in memory, plan decision 6),
// and what mk-admin reads from a -target-file. The secrets (Password, SecretKey) are never logged: String leaves
// them out, and no error carries them.
//
//	{"type":"local","path":"/mnt/backup"}
//	{"type":"webdav","url":"https://u12345-sub1.your-storagebox.de/mailkern","user":"u12345-sub1","password":"..."}
//	{"type":"s3","endpoint":"https://fsn1.your-objectstorage.com","region":"fsn1","bucket":"example-backups",
//	 "prefix":"mailkern","accessKey":"...","secretKey":"..."}
type TargetConfig struct {
	Type string `json:"type"`
	// local
	Path string `json:"path,omitempty"`
	// webdav
	URL      string `json:"url,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	// s3
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	AccessKey string `json:"accessKey,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
}

// String describes the config without its secrets (also what %v and %+v print).
func (c TargetConfig) String() string {
	switch c.Type {
	case TypeLocal:
		return "local " + c.Path
	case TypeWebDAV:
		return "webdav " + redactURL(c.URL) + " as " + c.User
	case TypeS3:
		return "s3 " + redactURL(c.Endpoint) + " bucket " + c.Bucket + " prefix " + c.Prefix + " key " + c.AccessKey
	}
	return "target of type " + fmt.Sprintf("%q", c.Type)
}

// GoString is String, so %#v does not print the secrets either.
func (c TargetConfig) GoString() string { return c.String() }

// ParseTargetConfig reads a target's JSON: one object, no field that is not known, nothing after it.
func ParseTargetConfig(data []byte) (TargetConfig, error) {
	var c TargetConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		// say where it is wrong, never the input's text: it holds the secrets
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &se):
			return c, fmt.Errorf("backup: the target is not JSON (at byte %d)", se.Offset)
		case errors.As(err, &te):
			return c, fmt.Errorf("backup: the target's field %q has the wrong type", te.Field)
		}
		return c, fmt.Errorf("backup: the target does not read: %v", err) // an unknown field, or the input's end
	}
	if dec.More() {
		return c, errors.New("backup: the target holds more than one JSON object")
	}
	return c, nil
}

// OpenTarget makes the target a config names. client is the remote targets' HTTP client; nil is NewHTTPClient(nil).
func OpenTarget(c TargetConfig, client *http.Client) (Target, error) {
	only := func(allowed ...string) error {
		set := map[string]string{"path": c.Path, "url": c.URL, "user": c.User, "password": c.Password, "endpoint": c.Endpoint,
			"region": c.Region, "bucket": c.Bucket, "prefix": c.Prefix, "accessKey": c.AccessKey, "secretKey": c.SecretKey}
		for k, v := range set {
			if v != "" && !slices.Contains(allowed, k) {
				return fmt.Errorf("backup: a %s target has no field %q", c.Type, k)
			}
		}
		return nil
	}
	switch c.Type {
	case TypeLocal:
		if err := only("path"); err != nil {
			return nil, err
		}
		return NewLocal(filepath.Clean(c.Path))
	case TypeWebDAV:
		if err := only("url", "user", "password"); err != nil {
			return nil, err
		}
		return NewWebDAV(c.URL, c.User, c.Password, client)
	case TypeS3:
		if err := only("endpoint", "region", "bucket", "prefix", "accessKey", "secretKey"); err != nil {
			return nil, err
		}
		return NewS3(S3Config{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix,
			AccessKey: c.AccessKey, SecretKey: c.SecretKey, Client: client})
	}
	return nil, fmt.Errorf("backup: %q is not a target type (local, webdav or s3)", c.Type)
}

// CheckTarget proves a target works before a set relies on it: it writes a small file in a directory of its own,
// lists it with its size, reads it back, removes it and sees it gone. The error says which step failed and why.
// The directory's name is not a set's, so retention never takes it for one.
//
// The file goes up as a tenant's file does, from a source of unknown length: on WebDAV a chunked PUT, so a server
// that refuses those fails here and not on the first night. What it does not try, CheckNotTried says.
func CheckTarget(ctx context.Context, t Target) error {
	dir := "mailkern-check-" + randomHex(6)
	name := dir + "/probe"
	want := []byte("mailkern backup target check " + randomHex(16) + "\n")
	step := func(what string, err error) error {
		return fmt.Errorf("backup: the check of %s failed at %s: %w", t, what, err)
	}
	// struct{ io.Reader } hides the length, as the pipe of a tenant's file has none
	if _, err := t.Put(ctx, name, struct{ io.Reader }{bytes.NewReader(want)}); err != nil {
		return step("writing a file", err)
	}
	cleanup := func() { _ = t.Delete(context.WithoutCancel(ctx), dir) }
	entries, err := t.List(ctx, dir)
	if err != nil {
		cleanup()
		return step("listing", err)
	}
	if len(entries) != 1 || entries[0].Name != "probe" || entries[0].Dir || entries[0].Size != int64(len(want)) {
		cleanup()
		return step("listing", fmt.Errorf("the file written is not listed with its %d bytes", len(want)))
	}
	rc, err := t.Get(ctx, name)
	if err != nil {
		cleanup()
		return step("reading back", err)
	}
	got, err := io.ReadAll(io.LimitReader(rc, int64(len(want))+1))
	rc.Close()
	if err != nil {
		cleanup()
		return step("reading back", err)
	}
	if !bytes.Equal(got, want) {
		cleanup()
		return step("reading back", errors.New("what came back is not what was written"))
	}
	if err := t.Delete(ctx, dir); err != nil {
		return step("removing", err)
	}
	if entries, err := t.List(ctx, dir); err != nil || len(entries) != 0 {
		if err == nil {
			err = errors.New("the file is still listed")
		}
		return step("removing", err)
	}
	return nil
}

// CheckNotTried says what CheckTarget does not try on t that a real set does, "" when nothing: on S3, a file of
// s3PartSize or more goes up as a multipart upload, and the check's small file does not.
func CheckNotTried(t Target) string {
	if s, ok := t.(*S3); ok {
		return fmt.Sprintf("a multipart upload, which a file of %d MiB or more uses, was not tried", s.partSize>>20)
	}
	return ""
}
