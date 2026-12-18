// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// WebDAV is a target on a WebDAV server over HTTPS: the Hetzner Storage Box (https://uNNNNN.your-storagebox.de,
// or a sub-account's uNNNNN-subN, with WebDAV switched on in its settings), or any other. Plain RFC 4918: PUT,
// GET, PROPFIND, MKCOL, MOVE and DELETE, with HTTP Basic authentication, Go standard library only (the owner's
// decision 5 of plan #1146).
//
// A file is uploaded under a hidden temporary name in its directory and then moved to its name, so the target
// never lists a file that is not complete. Hetzner's notes: the address must be the box's own name (a CNAME to it
// does not work), and the box does not report its free space over WebDAV.
type WebDAV struct {
	base   *url.URL // ends with "/"
	user   string
	pass   string
	client *http.Client

	mu   sync.Mutex
	made map[string]bool // directories known to exist
}

// NewWebDAV is a target under rawURL (https://host/optional/base/path), logging in as user with password. The
// base path's directories are made when a set is first written. client nil is NewHTTPClient(nil).
func NewWebDAV(rawURL, user, password string, client *http.Client) (*WebDAV, error) {
	u, err := remoteURL("WebDAV", rawURL)
	if err != nil {
		return nil, err
	}
	if err := checkSegments("WebDAV path", u.Path); err != nil {
		return nil, err
	}
	if user == "" || password == "" {
		return nil, errors.New("backup: a WebDAV target needs a user and a password")
	}
	if client == nil {
		client = NewHTTPClient(nil)
	}
	b := *u
	b.Path = "/" + strings.Trim(u.Path, "/")
	if b.Path != "/" {
		b.Path += "/"
	}
	b.RawPath = ""
	return &WebDAV{base: &b, user: user, pass: password, client: client, made: map[string]bool{}}, nil
}

// String names the target without the password.
func (w *WebDAV) String() string { return "WebDAV " + w.base.String() + " as " + w.user }

// url is a name's URL; dir adds the trailing "/" of a collection.
func (w *WebDAV) url(parts []string, dir bool) string {
	u := *w.base
	u.Path = w.base.Path + strings.Join(parts, "/")
	if dir && len(parts) > 0 {
		u.Path += "/"
	}
	return u.String()
}

func (w *WebDAV) do(ctx context.Context, op, method, target string, body io.Reader, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("backup: %s on %s: %w", op, w, err)
	}
	if l, ok := body.(interface{ Len() int }); ok {
		req.ContentLength = int64(l.Len())
	}
	req.SetBasicAuth(w.user, w.pass)
	req.Header.Set("User-Agent", userAgent)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, describe(w.String(), op, err)
	}
	return resp, nil
}

func (w *WebDAV) statusErr(op string, resp *http.Response) error {
	drain(resp)
	return &StatusError{Target: w.String(), Op: op, Code: resp.StatusCode, Why: statusWhy(resp.StatusCode, resp)}
}

// mkdirs makes the base path's directories and dir (one segment, or none), each once per target.
func (w *WebDAV) mkdirs(ctx context.Context, dir []string) error {
	var segs []string
	if b := strings.Trim(w.base.Path, "/"); b != "" {
		segs = strings.Split(b, "/")
	}
	var want []string
	for i := range segs {
		want = append(want, "/"+strings.Join(segs[:i+1], "/")+"/")
	}
	if len(dir) > 0 {
		want = append(want, w.base.Path+strings.Join(dir, "/")+"/")
	}
	for _, p := range want {
		w.mu.Lock()
		known := w.made[p]
		w.mu.Unlock()
		if known {
			continue
		}
		u := *w.base
		u.Path = p
		resp, err := w.do(ctx, "making a directory", "MKCOL", u.String(), nil, nil)
		if err != nil {
			return err
		}
		switch resp.StatusCode {
		case http.StatusCreated, http.StatusOK, http.StatusNoContent, http.StatusMethodNotAllowed:
			// made, or there already (405: MKCOL on a name that exists)
			drain(resp)
		default:
			return w.statusErr("making the directory "+p, resp)
		}
		w.mu.Lock()
		w.made[p] = true
		w.mu.Unlock()
	}
	return nil
}

// Put uploads under a hidden name beside name, then moves it to name (Overwrite: T). A failure on the way removes
// the hidden file.
func (w *WebDAV) Put(ctx context.Context, name string, r io.Reader) (int64, error) {
	parts, err := splitName(name, false)
	if err != nil {
		return 0, err
	}
	dir := parts[:len(parts)-1]
	if err := w.mkdirs(ctx, dir); err != nil {
		return 0, err
	}
	tmp := w.url(append(slices.Clone(dir), ".put-"+randomHex(8)), false)
	cr := &countingReader{r: ctxReader{ctx, r}}
	var body io.Reader = cr
	if l, ok := r.(interface{ Len() int }); ok {
		body = sizedReader{cr, l.Len()}
	}
	op := "uploading " + name
	resp, err := w.do(ctx, op, http.MethodPut, tmp, body, nil)
	if err != nil {
		w.removeTemp(ctx, tmp)
		if ctx.Err() != nil {
			return cr.n.Load(), ctx.Err()
		}
		return cr.n.Load(), err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		err := w.statusErr(op, resp)
		w.removeTemp(ctx, tmp)
		return cr.n.Load(), err
	}
	drain(resp)
	resp, err = w.do(ctx, "moving "+name+" into place", "MOVE", tmp, nil, map[string]string{
		"Destination": w.url(parts, false), "Overwrite": "T",
	})
	if err != nil {
		w.removeTemp(ctx, tmp)
		return cr.n.Load(), err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		err := w.statusErr("moving "+name+" into place", resp)
		w.removeTemp(ctx, tmp)
		return cr.n.Load(), err
	}
	drain(resp)
	return cr.n.Load(), nil
}

// sizedReader gives an upload a known length (a Content-Length, not chunked) when the source knows it.
type sizedReader struct {
	io.Reader
	n int
}

func (s sizedReader) Len() int { return s.n }

func (w *WebDAV) removeTemp(ctx context.Context, tmp string) {
	if resp, err := w.do(context.WithoutCancel(ctx), "removing an upload's temporary file", http.MethodDelete, tmp, nil, nil); err == nil {
		drain(resp)
	}
}

func (w *WebDAV) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	parts, err := splitName(name, false)
	if err != nil {
		return nil, err
	}
	resp, err := w.do(ctx, "reading "+name, http.MethodGet, w.url(parts, false), nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, nil
	case http.StatusNotFound:
		drain(resp)
		return nil, ErrNotFound
	}
	return nil, w.statusErr("reading "+name, resp)
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/></d:prop></d:propfind>`

type davMultistatus struct {
	Responses []struct {
		Href     string `xml:"href"`
		Propstat []struct {
			Status string `xml:"status"`
			Prop   struct {
				ResourceType struct {
					Collection *struct{} `xml:"collection"`
				} `xml:"resourcetype"`
				Length string `xml:"getcontentlength"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

// List is a PROPFIND of depth 1 on the directory.
func (w *WebDAV) List(ctx context.Context, dir string) ([]Entry, error) {
	parts, err := splitName(dir, true)
	if err != nil {
		return nil, err
	}
	op := "listing " + dir
	if dir == "" {
		op = "listing the top"
	}
	target := w.url(parts, true)
	resp, err := w.do(ctx, op, "PROPFIND", target, strings.NewReader(propfindBody), map[string]string{
		"Depth": "1", "Content-Type": "application/xml; charset=utf-8",
	})
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusMultiStatus:
	case http.StatusNotFound:
		drain(resp)
		return nil, nil
	default:
		return nil, w.statusErr(op, resp)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return nil, describe(w.String(), op, err)
	}
	if len(data) > maxReply {
		return nil, fmt.Errorf("backup: %s on %s: the listing is larger than %d bytes", op, w, maxReply)
	}
	var ms davMultistatus
	if err := xml.NewDecoder(bytes.NewReader(data)).Decode(&ms); err != nil {
		return nil, fmt.Errorf("backup: %s on %s: the answer is not a WebDAV listing: %v", op, w, err)
	}
	want := strings.TrimSuffix(w.base.Path+strings.Join(parts, "/"), "/")
	if want == "" {
		want = "/" // the server's root
	}
	var out []Entry
	for _, r := range ms.Responses {
		hu, err := url.Parse(strings.TrimSpace(r.Href))
		if err != nil {
			continue
		}
		p := strings.TrimSuffix(hu.Path, "/")
		if p == want || path.Dir(p) != want {
			continue // the directory itself, or not in it
		}
		name := path.Base(p)
		if !ValidName(name) {
			continue // an upload's temporary file, or not ours
		}
		e := Entry{Name: name}
		for _, ps := range r.Propstat {
			if !strings.Contains(ps.Status, " 200") {
				continue
			}
			if ps.Prop.ResourceType.Collection != nil {
				e.Dir = true
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.Length), 10, 64); err == nil {
				e.Size = n
			}
		}
		if e.Dir {
			e.Size = 0
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Delete removes a file, or a directory with what it holds (RFC 4918 9.6.1).
func (w *WebDAV) Delete(ctx context.Context, name string) error {
	parts, err := splitName(name, false)
	if err != nil {
		return err
	}
	op := "removing " + name
	for _, dir := range []bool{false, true} {
		resp, err := w.do(ctx, op, http.MethodDelete, w.url(parts, dir), nil, nil)
		if err != nil {
			return err
		}
		switch {
		case resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound:
			drain(resp)
			if len(parts) == 1 {
				w.mu.Lock()
				delete(w.made, w.base.Path+parts[0]+"/")
				w.mu.Unlock()
			}
			return nil
		case !dir && resp.StatusCode >= 300 && resp.StatusCode < 400:
			drain(resp) // a server that wants a collection's "/": once more with it
			continue
		case resp.StatusCode == http.StatusMultiStatus:
			drain(resp)
			return fmt.Errorf("backup: %s on %s: some of it could not be removed", op, w)
		}
		return w.statusErr(op, resp)
	}
	return fmt.Errorf("backup: %s on %s: the server keeps redirecting", op, w)
}
