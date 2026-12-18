// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Local fakes of the two protocols, in memory, over TLS: what the remote targets are tested against (plan #1146,
// S2: "against a test box, or a local fake of the protocol").

func tlsServer(t *testing.T, h http.Handler) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, NewHTTPClient(pool)
}

// fakeDAV is a WebDAV server: files and collections by path, Basic authentication.
type fakeDAV struct {
	user, pass string
	mu         sync.Mutex
	files      map[string][]byte
	dirs       map[string]bool
	// putLimit > 0 refuses an upload larger than it with 507 (the box is full)
	putLimit int
	// fullURLs gives the listing's hrefs as full URLs instead of paths
	fullURLs bool
	methods  []string
	// putLengths is each PUT's Content-Length, -1 for a chunked one
	putLengths []int64
}

func newFakeDAV(user, pass string) *fakeDAV {
	return &fakeDAV{user: user, pass: pass, files: map[string][]byte{}, dirs: map[string]bool{"/": true}}
}

func (f *fakeDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u, p, ok := r.BasicAuth()
	if !ok || u != f.user || p != f.pass {
		w.Header().Set("WWW-Authenticate", `Basic realm="box"`)
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.methods = append(f.methods, r.Method)
	p = r.URL.Path
	clean := strings.TrimSuffix(p, "/")
	if clean == "" {
		clean = "/"
	}
	parentOK := func(x string) bool { return f.dirs[path.Dir(x)] }
	switch r.Method {
	case "MKCOL":
		switch {
		case f.dirs[clean] || f.files[clean] != nil:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case !parentOK(clean):
			w.WriteHeader(http.StatusConflict)
		default:
			f.dirs[clean] = true
			w.WriteHeader(http.StatusCreated)
		}
	case http.MethodPut:
		f.putLengths = append(f.putLengths, r.ContentLength)
		if !parentOK(clean) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		if f.putLimit > 0 && len(data) > f.putLimit {
			w.WriteHeader(http.StatusInsufficientStorage)
			return
		}
		f.files[clean] = data
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet:
		data, ok := f.files[clean]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	case "MOVE":
		d, err := url.Parse(r.Header.Get("Destination"))
		if err != nil || d.Host != r.Host {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		data, ok := f.files[clean]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		dst := d.Path
		_, exists := f.files[dst]
		if exists && r.Header.Get("Overwrite") == "F" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		f.files[dst] = data
		delete(f.files, clean)
		if exists {
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
	case http.MethodDelete:
		found := false
		if _, ok := f.files[clean]; ok {
			delete(f.files, clean)
			found = true
		}
		if f.dirs[clean] && clean != "/" {
			for k := range f.files {
				if strings.HasPrefix(k, clean+"/") {
					delete(f.files, k)
				}
			}
			for k := range f.dirs {
				if k == clean || strings.HasPrefix(k, clean+"/") {
					delete(f.dirs, k)
				}
			}
			found = true
		}
		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		if r.Header.Get("Depth") != "1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if !f.dirs[clean] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
		entry := func(p string, dir bool, size int) {
			href := (&url.URL{Path: p}).EscapedPath()
			if dir && p != "/" {
				href += "/"
			}
			if f.fullURLs {
				href = "https://" + r.Host + href
			}
			b.WriteString("<D:response><D:href>" + href + "</D:href><D:propstat><D:prop>")
			if dir {
				b.WriteString("<D:resourcetype><D:collection/></D:resourcetype>")
			} else {
				b.WriteString("<D:resourcetype/><D:getcontentlength>" + strconv.Itoa(size) + "</D:getcontentlength>")
			}
			b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
		}
		entry(clean, true, 0)
		for k := range f.dirs {
			if k != "/" && path.Dir(k) == clean {
				entry(k, true, 0)
			}
		}
		for k, v := range f.files {
			if path.Dir(k) == clean {
				entry(k, false, len(v))
			}
		}
		b.WriteString("</D:multistatus>")
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, b.String())
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeDAV) fileNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.files {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// fakeS3 is an S3 store with one bucket: objects, ListObjectsV2 (pages of pageSize), multipart uploads, and a
// check of every request's SigV4 signature and payload hash.
type fakeS3 struct {
	t                  *testing.T
	bucket, region     string
	access, secret     string
	pageSize           int
	mu                 sync.Mutex
	objects            map[string][]byte
	uploads            map[string]map[int][]byte
	aborted, completed int
	failPart           int // > 0: that part number fails with 500
	parts              int
	completeErrorIn200 bool
	ignorePrefix       bool // the listing gives every key, whatever the prefix
	failAbort          bool // aborting an upload fails with 500 and leaves it open
}

func newFakeS3(t *testing.T) *fakeS3 {
	return &fakeS3{t: t, bucket: "example-backups", region: "fsn1", access: "EXAMPLEACCESS", secret: "example-secret",
		pageSize: 2, objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
}

func s3Fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>m</Message></Error>`, code)
}

// verify recomputes the signature from the headers the request says it signed.
func (f *fakeS3) verify(r *http.Request, body []byte) string {
	auth := r.Header.Get("Authorization")
	var cred, signedHdrs string
	for _, part := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ", ") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "Credential":
			cred = v
		case "SignedHeaders":
			signedHdrs = v
		}
	}
	access, _, _ := strings.Cut(cred, "/")
	if access != f.access {
		return "InvalidAccessKeyId"
	}
	sum := sha256.Sum256(body)
	if r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) {
		return "XAmzContentSHA256Mismatch"
	}
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		return "AccessDenied"
	}
	clone, _ := http.NewRequest(r.Method, "https://"+r.Host+r.URL.RequestURI(), nil)
	clone.Host = r.Host
	for _, h := range strings.Split(signedHdrs, ";") {
		if h != "host" {
			clone.Header[http.CanonicalHeaderKey(h)] = r.Header.Values(h)
		}
	}
	signV4(clone, r.Header.Get("X-Amz-Content-Sha256"), f.access, f.secret, f.region, at)
	if clone.Header.Get("Authorization") != auth {
		return "SignatureDoesNotMatch"
	}
	return ""
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if code := f.verify(r, body); code != "" {
		s3Fail(w, http.StatusForbidden, code)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != f.bucket {
		s3Fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	q := r.URL.Query()
	switch {
	case key == "" && r.Method == http.MethodGet && q.Get("list-type") == "2":
		f.list(w, q)
	case r.Method == http.MethodPost && q.Has("uploads"):
		id := randomHex(8)
		f.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, f.bucket, key, id)
	case r.Method == http.MethodPut && q.Has("uploadId"):
		up, ok := f.uploads[q.Get("uploadId")]
		if !ok {
			s3Fail(w, http.StatusNotFound, "NoSuchUpload")
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.parts++
		if n == f.failPart {
			s3Fail(w, http.StatusInternalServerError, "InternalError")
			return
		}
		up[n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(body)))
	case r.Method == http.MethodPost && q.Has("uploadId"):
		up, ok := f.uploads[q.Get("uploadId")]
		if !ok {
			s3Fail(w, http.StatusNotFound, "NoSuchUpload")
			return
		}
		if f.completeErrorIn200 {
			fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>InternalError</Code></Error>`)
			return
		}
		var c s3Complete
		if err := xml.Unmarshal(body, &c); err != nil || len(c.Parts) != len(up) {
			s3Fail(w, http.StatusBadRequest, "InvalidPart")
			return
		}
		var all []byte
		for i, p := range c.Parts {
			if p.PartNumber != i+1 || p.ETag != fmt.Sprintf(`"%x"`, sha256.Sum256(up[p.PartNumber])) {
				s3Fail(w, http.StatusBadRequest, "InvalidPart")
				return
			}
			all = append(all, up[p.PartNumber]...)
		}
		f.objects[key] = all
		delete(f.uploads, q.Get("uploadId"))
		f.completed++
		fmt.Fprint(w, `<CompleteMultipartUploadResult><Key>k</Key></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		if f.failAbort {
			s3Fail(w, http.StatusInternalServerError, "InternalError")
			return
		}
		delete(f.uploads, q.Get("uploadId"))
		f.aborted++
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		f.objects[key] = body
	case r.Method == http.MethodGet:
		data, ok := f.objects[key]
		if !ok {
			s3Fail(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		_, _ = w.Write(data)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		s3Fail(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

// list is ListObjectsV2: keys under prefix, folded at the delimiter, in pages of pageSize.
func (f *fakeS3) list(w http.ResponseWriter, q url.Values) {
	prefix, delim := q.Get("prefix"), q.Get("delimiter")
	if f.ignorePrefix {
		prefix = ""
	}
	type item struct {
		name string
		dir  bool
		size int
	}
	seen := map[string]bool{}
	var items []item
	for k, v := range f.objects {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		if delim != "" {
			if i := strings.Index(rest, delim); i >= 0 {
				p := prefix + rest[:i+1]
				if !seen[p] {
					seen[p] = true
					items = append(items, item{name: p, dir: true})
				}
				continue
			}
		}
		items = append(items, item{name: k, size: len(v)})
	}
	slices.SortFunc(items, func(a, b item) int { return strings.Compare(a.name, b.name) })
	start := 0
	if tok := q.Get("continuation-token"); tok != "" {
		start, _ = strconv.Atoi(tok)
	}
	end := min(start+f.pageSize, len(items))
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, it := range items[start:end] {
		if it.dir {
			fmt.Fprintf(&b, "<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>", it.name)
		} else {
			fmt.Fprintf(&b, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", it.name, it.size)
		}
	}
	if end < len(items) {
		fmt.Fprintf(&b, "<IsTruncated>true</IsTruncated><NextContinuationToken>%d</NextContinuationToken>", end)
	} else {
		b.WriteString("<IsTruncated>false</IsTruncated>")
	}
	b.WriteString("</ListBucketResult>")
	_, _ = io.WriteString(w, b.String())
}

func (f *fakeS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objects {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
