package jmapd

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The pieces the standard methods (RFC 8620, 5) share: arguments, the account, creation ids and SetErrors.

// setError is a SetError (RFC 8620, 5.3).
type setError struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Properties  []string `json:"properties,omitempty"`
	// InvalidRecipients names the recipients refused (EmailSubmission, invalidRecipients).
	InvalidRecipients []string `json:"invalidRecipients,omitempty"`
	// ExistingID names the object that is there already (alreadyExists, RFC 8620, 5.4).
	ExistingID string `json:"existingId,omitempty"`
}

func invalidArguments(desc string) *methodError {
	return &methodError{Type: "invalidArguments", Description: desc}
}

// decodeArgs reads a method's arguments into a struct: an argument it does not know, or of the wrong type, is
// invalidArguments.
func decodeArgs(args map[string]json.RawMessage, into any) *methodError {
	b, err := json.Marshal(args)
	if err != nil {
		return invalidArguments("The arguments cannot be read.")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return invalidArguments("The arguments do not fit the method: " + printable(err.Error(), 200))
	}
	return nil
}

// errStore is a store failure: logged, and answered serverFail.
var errStore = errors.New("jmapd: the mail store failed")

// mailbox checks the accountId and opens the account's mailbox.
func (c *call) mailbox(acct *string) (*store.Handle, *methodError) {
	switch {
	case acct == nil:
		return nil, invalidArguments("accountId is required.")
	case *acct != accountID(c.account.Mailbox):
		return nil, &methodError{Type: "accountNotFound"}
	case c.srv.store == nil:
		return nil, &methodError{Type: "serverFail", Description: "The mail store is not available."}
	}
	h, err := c.srv.store.Open(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	return h, nil
}

// storeFailed logs a store error and answers serverFail; the text stays in the log.
func (c *call) storeFailed(err error) *methodError {
	c.srv.log.Error("jmap store error", "account", accountID(c.account.Mailbox), "error", err.Error())
	return &methodError{Type: "serverFail", Description: "The mail store failed."}
}

// resolveID turns a creation reference "#name" into the id made for it earlier in the request (RFC 8620, 5.3).
func (c *call) resolveID(id string) (string, bool) {
	if strings.HasPrefix(id, "#") {
		v, ok := c.created[id[1:]]
		return v, ok
	}
	return id, true
}

// sameJSON reports whether a JSON value equals a Go value as it would be sent.
func sameJSON(raw json.RawMessage, v any) bool {
	enc, err := json.Marshal(v)
	if err != nil {
		return false
	}
	var a, b any
	if json.Unmarshal(raw, &a) != nil || json.Unmarshal(enc, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// orNil gives null for an empty map, as the /set responses want.
func orNil[M ~map[K]V, K comparable, V any](m M) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
