// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3 is a target in a bucket of S3-compatible storage over HTTPS: Hetzner Object Storage
// (https://fsn1.your-objectstorage.com and its other locations), AWS S3, MinIO and the like. The requests are
// signed with AWS Signature Version 4, written here on the standard library (crypto/hmac, crypto/sha256). The
// bucket is addressed by path (https://endpoint/bucket/key), which the S3-compatible stores accept.
//
// S3 has no directories: a name "set/file" is the object prefix+"set/file", and a set's directory is the objects
// under prefix+"set/". An object appears only when its upload is complete, so Put is all or nothing by the
// store's own rule. A file larger than one part goes up as a multipart upload, aborted when anything fails.
type S3 struct {
	endpoint *url.URL // scheme and host, and a path the store may sit under
	region   string
	bucket   string
	prefix   string // "" or ending with "/"
	access   string
	secret   string
	client   *http.Client
	now      func() time.Time
	partSize int
}

const (
	// s3PartSize is the size of an upload's parts, held in memory one at a time; s3MaxParts is S3's limit, so a
	// tenant's file may be up to 10000 parts of 16 MiB, about 156 GiB.
	s3PartSize = 16 << 20
	s3MaxParts = 10000
	emptySHA   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// S3Config is where an S3 target is and its key.
type S3Config struct {
	Endpoint  string // https://fsn1.your-objectstorage.com
	Region    string // the store's region name: fsn1 for Hetzner's Falkenstein, us-east-1 when the store has none
	Bucket    string
	Prefix    string // optional: the sets go under this path in the bucket
	AccessKey string
	SecretKey string
	Client    *http.Client // nil is NewHTTPClient(nil)
}

// NewS3 is a target in a bucket.
func NewS3(c S3Config) (*S3, error) {
	u, err := remoteURL("S3", c.Endpoint)
	if err != nil {
		return nil, err
	}
	if err := checkSegments("S3 endpoint path", u.Path); err != nil {
		return nil, err
	}
	if !validBucket(c.Bucket) {
		return nil, fmt.Errorf("backup: %q is not an S3 bucket name (3 to 63 of a-z, 0-9, '.' and '-')", c.Bucket)
	}
	if c.Region == "" || strings.ContainsAny(c.Region, "/ \n") {
		return nil, errors.New("backup: an S3 target needs its region (us-east-1 when the store names none)")
	}
	if err := checkSegments("S3 prefix", c.Prefix); err != nil {
		return nil, err
	}
	if c.AccessKey == "" || c.SecretKey == "" || strings.ContainsAny(c.AccessKey, "/ \n") {
		return nil, errors.New("backup: an S3 target needs its access key and secret key")
	}
	if c.Client == nil {
		c.Client = NewHTTPClient(nil)
	}
	ep := *u
	ep.Path = strings.TrimSuffix(u.Path, "/")
	ep.RawPath = ""
	prefix := strings.Trim(c.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	return &S3{endpoint: &ep, region: c.Region, bucket: c.Bucket, prefix: prefix, access: c.AccessKey, secret: c.SecretKey,
		client: c.Client, now: time.Now, partSize: s3PartSize}, nil
}

func validBucket(b string) bool {
	if len(b) < 3 || len(b) > 63 || b[0] == '.' || b[0] == '-' || b[len(b)-1] == '.' || b[len(b)-1] == '-' {
		return false
	}
	for i := range len(b) {
		c := b[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// String names the target without the keys.
func (s *S3) String() string {
	return "S3 " + s.endpoint.Host + s.endpoint.Path + "/" + s.bucket + "/" + s.prefix
}

func (s *S3) key(parts []string) string { return s.prefix + strings.Join(parts, "/") }

// objectURL is the URL of an object (key "") the bucket's, with a query.
func (s *S3) objectURL(key string, q url.Values) *url.URL {
	u := *s.endpoint
	u.Path = s.endpoint.Path + "/" + s.bucket
	if key != "" {
		u.Path += "/" + key
	}
	u.RawPath = awsEscapePath(u.Path)
	u.RawQuery = canonicalQuery(q)
	return &u
}

// request signs and sends one request; payload is its body (nil for none), sha256 its hash.
func (s *S3) request(ctx context.Context, op, method string, u *url.URL, payload []byte, hdr http.Header) (*http.Response, error) {
	var body io.Reader
	hash := emptySHA
	if payload != nil {
		body = bytes.NewReader(payload)
		sum := sha256.Sum256(payload)
		hash = hex.EncodeToString(sum[:])
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("backup: %s on %s: %w", op, s, err)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	signV4(req, hash, s.access, s.secret, s.region, s.now())
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, describe(s.String(), op, err)
	}
	return resp, nil
}

type s3Error struct {
	Code string `xml:"Code"`
}

// statusErr reads the store's error code and puts it into words.
func (s *S3) statusErr(op string, resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrMsg))
	drain(resp)
	var e s3Error
	_ = xml.Unmarshal(data, &e)
	return s.codeErr(op, resp.StatusCode, e.Code, resp)
}

func (s *S3) codeErr(op string, status int, code string, resp *http.Response) error {
	why := ""
	switch code {
	case "InvalidAccessKeyId":
		why = "the store does not know the access key"
	case "SignatureDoesNotMatch":
		why = "the secret key does not match the access key (or the region is wrong)"
	case "AuthorizationHeaderMalformed", "AuthorizationQueryParametersError":
		why = "the store refused the signature's region; check the region"
	case "AccessDenied", "AllAccessDisabled":
		why = "the key may not do this in the bucket"
	case "NoSuchBucket":
		why = "the bucket does not exist; make it first"
	case "PermanentRedirect", "TemporaryRedirect":
		why = "the bucket is at another endpoint; check the endpoint and the region"
	case "RequestTimeTooSkewed":
		why = "this machine's clock is too far from the store's; check the time"
	case "QuotaExceeded", "EntityTooLarge":
		why = "the store refused the size; the bucket's quota may be full"
	default:
		why = statusWhy(status, resp)
	}
	return &StatusError{Target: s.String(), Op: op, Code: status, S3Code: code, Why: why}
}

// Put uploads one object, or a multipart upload of parts of partSize.
func (s *S3) Put(ctx context.Context, name string, r io.Reader) (int64, error) {
	parts, err := splitName(name, false)
	if err != nil {
		return 0, err
	}
	key := s.key(parts)
	op := "uploading " + name
	first, err := readPart(ctx, r, s.partSize)
	if err != nil {
		return int64(len(first)), err
	}
	if len(first) < s.partSize {
		if err := s.putObject(ctx, op, key, first); err != nil {
			return 0, err
		}
		return int64(len(first)), nil
	}
	return s.multipart(ctx, op, key, first, r)
}

// readPart reads up to n bytes; fewer means the source ended.
func readPart(ctx context.Context, r io.Reader, n int) ([]byte, error) {
	var buf bytes.Buffer
	_, err := io.CopyN(&buf, ctxReader{ctx, r}, int64(n))
	if err != nil && !errors.Is(err, io.EOF) {
		return buf.Bytes(), err
	}
	return buf.Bytes(), nil
}

func (s *S3) putObject(ctx context.Context, op, key string, data []byte) error {
	resp, err := s.request(ctx, op, http.MethodPut, s.objectURL(key, nil), data, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return s.statusErr(op, resp)
	}
	drain(resp)
	return nil
}

type s3Initiate struct {
	UploadID string `xml:"UploadId"`
}

type s3CompletePart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type s3Complete struct {
	XMLName xml.Name         `xml:"CompleteMultipartUpload"`
	Parts   []s3CompletePart `xml:"Part"`
}

func (s *S3) multipart(ctx context.Context, op, key string, first []byte, r io.Reader) (int64, error) {
	resp, err := s.request(ctx, op, http.MethodPost, s.objectURL(key, url.Values{"uploads": {""}}), nil, nil)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, s.statusErr(op, resp)
	}
	var ini s3Initiate
	err = xml.NewDecoder(io.LimitReader(resp.Body, maxErrMsg)).Decode(&ini)
	drain(resp)
	if err != nil || ini.UploadID == "" {
		return 0, fmt.Errorf("backup: %s on %s: the store did not start the upload", op, s)
	}
	abort := func(err error) (int64, error) {
		if aerr := s.abortUpload(ctx, key, ini.UploadID); aerr != nil {
			return 0, fmt.Errorf("%w; %w", err, aerr)
		}
		return 0, err
	}
	var done s3Complete
	var total int64
	part := first
	for n := 1; ; n++ {
		if n > s3MaxParts {
			return abort(fmt.Errorf("backup: %s on %s: larger than %d parts of %d bytes", op, s, s3MaxParts, s.partSize))
		}
		u := s.objectURL(key, url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {ini.UploadID}})
		resp, err := s.request(ctx, op, http.MethodPut, u, part, nil)
		if err != nil {
			return abort(err)
		}
		if resp.StatusCode != http.StatusOK {
			return abort(s.statusErr(op, resp))
		}
		etag := resp.Header.Get("ETag")
		drain(resp)
		if etag == "" {
			return abort(fmt.Errorf("backup: %s on %s: the store gave no ETag for part %d", op, s, n))
		}
		done.Parts = append(done.Parts, s3CompletePart{PartNumber: n, ETag: etag})
		total += int64(len(part))
		if len(part) < s.partSize {
			break
		}
		if part, err = readPart(ctx, r, s.partSize); err != nil {
			return abort(err)
		}
		if len(part) == 0 {
			break
		}
	}
	body, _ := xml.Marshal(done)
	u := s.objectURL(key, url.Values{"uploadId": {ini.UploadID}})
	resp, err = s.request(ctx, op, http.MethodPost, u, body, http.Header{"Content-Type": {"application/xml"}})
	if err != nil {
		return abort(err)
	}
	if resp.StatusCode != http.StatusOK {
		return abort(s.statusErr(op, resp))
	}
	// S3 may answer 200 and put the failure in the body
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrMsg))
	drain(resp)
	if err != nil {
		return abort(describe(s.String(), op, err))
	}
	var e struct {
		XMLName xml.Name
		Code    string `xml:"Code"`
	}
	if xml.Unmarshal(data, &e) != nil || e.XMLName.Local == "Error" {
		return abort(s.codeErr(op, http.StatusOK, e.Code, nil))
	}
	return total, nil
}

// StrayUploadError is a multipart upload that failed and could not be aborted either: its parts stay on the store,
// unseen in any listing of objects and billed, until someone aborts it (docs/OPERATIONS.md, "Stray multipart
// uploads"). It names the upload, never a key or a password.
type StrayUploadError struct {
	Target   string
	Key      string
	UploadID string
	Err      error // why the abort failed
}

func (e *StrayUploadError) Error() string {
	return fmt.Sprintf("aborting the multipart upload of %s on %s failed too (%v): its parts stay on the store and are billed until they are aborted; upload id %s (see \"Stray multipart uploads\" in docs/OPERATIONS.md)",
		e.Key, e.Target, e.Err, e.UploadID)
}

func (e *StrayUploadError) Unwrap() error { return e.Err }

// abortUpload aborts a multipart upload, even when ctx has ended; nil when the store confirms it.
func (s *S3) abortUpload(ctx context.Context, key, uploadID string) error {
	op := "aborting an upload"
	stray := func(err error) error {
		return &StrayUploadError{Target: s.String(), Key: key, UploadID: uploadID, Err: err}
	}
	u := s.objectURL(key, url.Values{"uploadId": {uploadID}})
	resp, err := s.request(context.WithoutCancel(ctx), op, http.MethodDelete, u, nil, nil)
	if err != nil {
		return stray(err)
	}
	// 204 is S3's answer; 404 NoSuchUpload means nothing is left of it
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		return stray(s.statusErr(op, resp))
	}
	drain(resp)
	return nil
}

func (s *S3) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	parts, err := splitName(name, false)
	if err != nil {
		return nil, err
	}
	op := "reading " + name
	resp, err := s.request(ctx, op, http.MethodGet, s.objectURL(s.key(parts), nil), nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, nil
	case http.StatusNotFound:
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrMsg))
		drain(resp)
		var e s3Error
		if xml.Unmarshal(data, &e) == nil && e.Code == "NoSuchBucket" {
			return nil, s.codeErr(op, http.StatusNotFound, e.Code, nil)
		}
		return nil, ErrNotFound
	}
	return nil, s.statusErr(op, resp)
}

type s3List struct {
	Contents []struct {
		Key  string `xml:"Key"`
		Size int64  `xml:"Size"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

// listAll pages through ListObjectsV2 under prefix (with delimiter "/" or none).
func (s *S3) listAll(ctx context.Context, op, prefix string, delimited bool, each func(s3List)) error {
	token := ""
	for range 100000 {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if delimited {
			q.Set("delimiter", "/")
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := s.request(ctx, op, http.MethodGet, s.objectURL("", q), nil, nil)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return s.statusErr(op, resp)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
		drain(resp)
		if err != nil {
			return describe(s.String(), op, err)
		}
		var l s3List
		if len(data) > maxReply || xml.Unmarshal(data, &l) != nil {
			return fmt.Errorf("backup: %s on %s: the answer is not an S3 listing", op, s)
		}
		each(l)
		if !l.IsTruncated {
			return nil
		}
		if l.NextContinuationToken == "" || l.NextContinuationToken == token {
			return fmt.Errorf("backup: %s on %s: the listing does not go on", op, s)
		}
		token = l.NextContinuationToken
	}
	return fmt.Errorf("backup: %s on %s: the listing does not end", op, s)
}

func (s *S3) List(ctx context.Context, dir string) ([]Entry, error) {
	parts, err := splitName(dir, true)
	if err != nil {
		return nil, err
	}
	prefix := s.prefix
	if len(parts) > 0 {
		prefix = s.key(parts) + "/"
	}
	op := "listing " + dir
	if dir == "" {
		op = "listing the top"
	}
	var out []Entry
	err = s.listAll(ctx, op, prefix, true, func(l s3List) {
		for _, c := range l.Contents {
			if n, ok := strings.CutPrefix(c.Key, prefix); ok && ValidName(n) {
				out = append(out, Entry{Name: n, Size: c.Size})
			}
		}
		for _, p := range l.CommonPrefixes {
			if n, ok := strings.CutPrefix(p.Prefix, prefix); ok && ValidName(strings.TrimSuffix(n, "/")) {
				out = append(out, Entry{Name: strings.TrimSuffix(n, "/"), Dir: true})
			}
		}
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Delete removes the object name and every object under name+"/".
func (s *S3) Delete(ctx context.Context, name string) error {
	parts, err := splitName(name, false)
	if err != nil {
		return err
	}
	op := "removing " + name
	key := s.key(parts)
	keys := []string{key}
	err = s.listAll(ctx, op, key+"/", false, func(l s3List) {
		for _, c := range l.Contents {
			// a store that ignored the prefix would list the whole bucket: only what is under name goes
			if strings.HasPrefix(c.Key, key+"/") {
				keys = append(keys, c.Key)
			}
		}
	})
	if err != nil {
		return err
	}
	for _, k := range keys {
		resp, err := s.request(ctx, op, http.MethodDelete, s.objectURL(k, nil), nil, nil)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
			return s.statusErr(op, resp)
		}
		drain(resp)
	}
	return nil
}

// signV4 signs req with AWS Signature Version 4 for the service s3: it sets X-Amz-Date, X-Amz-Content-Sha256 and
// Authorization, signing the host and every header req has.
func signV4(req *http.Request, payloadHash, access, secret, region string, now time.Time) {
	t := now.UTC()
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Del("Authorization")

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	headers := map[string]string{"host": host}
	for k, vs := range req.Header {
		lk := strings.ToLower(k)
		if lk == "user-agent" || lk == "content-length" || lk == "expect" {
			continue
		}
		trimmed := make([]string, len(vs))
		for i, v := range vs {
			trimmed[i] = strings.Join(strings.Fields(v), " ")
		}
		headers[lk] = strings.Join(trimmed, ",")
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")

	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{
		req.Method, path, canonicalQuery(req.URL.Query()), canonHeaders.String(), signed, payloadHash,
	}, "\n")
	scope := day + "/" + region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])

	k := hmacSHA256([]byte("AWS4"+secret), day)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// canonicalQuery is the query sorted by name and encoded as SigV4 wants it (RFC 3986: a space is %20).
func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := slices.Clone(q[k])
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, awsEscape(k, true)+"="+awsEscape(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// awsEscapePath encodes a path as SigV4 wants it, "/" kept.
func awsEscapePath(p string) string { return awsEscape(p, false) }

func awsEscape(s string, slash bool) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || c == '/' && !slash {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}
