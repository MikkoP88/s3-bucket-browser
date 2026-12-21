// Package apitest is the hermetic S3 endpoint every face's tests seat
// through: an in-process path-style S3 with ListObjectsV2, GetObject
// (with Range), HeadObject, PutObject (with the If-Match conditional
// grammar), CopyObject, DeleteObjects and the bucket-admin subresources —
// plus ListBuckets — so pkg/api and the terminal face run real transfers,
// edits, deletes and admin verbs with no network and no real bucket.
// Test-support only: nothing outside _test files may import it.
package apitest

import (
	"encoding/xml"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// FakeS3 is an in-process path-style S3 endpoint: enough of ListObjectsV2,
// GetObject, PutObject, CopyObject and DeleteObjects for an S3-sourced
// TransferCross to run hermetically (no network, no real bucket). Keys are
// stored per bucket; a key ending in "/" is an explicit folder marker.
type FakeS3 struct {
	Mu              sync.Mutex
	URL             string
	Objects         map[string]map[string]string // bucket → key → content
	Etags           map[string]map[string]string // bucket → key → etag (content-derived)
	Deleted         []string
	AdminOps        []string // admin subresource calls that landed, in order
	Created         []string // buckets CreateBucket (PUT /bucket) registered, in order
	SawChecksumMode bool     // some GET asked for response checksums
	// faults injects transient failures: "PUT bucket/key", "GET bucket/key",
	// "HEAD bucket/key", "LIST bucket/prefix" → how many requests to fail
	// with a 500 before serving honestly again (the retry rigs' lever).
	Faults map[string]int
}

// etagOf mints the store's content-addressed identity: same bytes, same
// etag — the grammar S3's MD5 etags follow, so a re-seeded overwrite is a
// new identity exactly the way a teammate's PUT would be.
func etagOf(content string) string {
	h := fnv.New32a()
	io.WriteString(h, content)
	return fmt.Sprintf("\"%08x\"", h.Sum32())
}

// fault fails the next n requests for one verb+key, then heals.
func (f *FakeS3) Fault(verb, bucket, key string, n int) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.Faults == nil {
		f.Faults = map[string]int{}
	}
	f.Faults[verb+" "+bucket+"/"+key] = n
}

// tripped consumes one fault for verb+key, reporting whether the request
// must fail.
func (f *FakeS3) Tripped(verb, bucket, key string) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	k := verb + " " + bucket + "/" + key
	if f.Faults[k] > 0 {
		f.Faults[k]--
		return true
	}
	return false
}

func NewFakeS3(buckets ...string) *FakeS3 {
	f := &FakeS3{Objects: map[string]map[string]string{}}
	for _, b := range buckets {
		f.Objects[b] = map[string]string{}
	}
	return f
}

func (f *FakeS3) Seed(bucket, key, content string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.SetLocked(bucket, key, content)
}

// setLocked writes content and its derived identity. Callers hold mu.
func (f *FakeS3) SetLocked(bucket, key, content string) {
	if f.Etags == nil {
		f.Etags = map[string]map[string]string{}
	}
	if f.Etags[bucket] == nil {
		f.Etags[bucket] = map[string]string{}
	}
	f.Objects[bucket][key] = content
	f.Etags[bucket][key] = etagOf(content)
}

// keys returns the live (non-deleted) keys of one bucket, sorted.
func (f *FakeS3) Keys(bucket string) []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	var out []string
	for k := range f.Objects[bucket] {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *FakeS3) DeletedKeys() []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Clone(f.Deleted)
}

// HasBucket reports whether the bucket is registered (seeded or created
// through CreateBucket).
func (f *FakeS3) HasBucket(bucket string) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	_, ok := f.Objects[bucket]
	return ok
}

// checksumModeSeen reports whether any object GET asked for response
// checksums — the integrity round's request-side assert.
func (f *FakeS3) ChecksumModeSeen() bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.SawChecksumMode
}

// SplitS3Path splits a path-style URL path into bucket and key.
func SplitS3Path(p string) (bucket, key string) {
	p = strings.TrimPrefix(p, "/")
	if i := strings.Index(p, "/"); i >= 0 {
		return p[:i], p[i+1:]
	}
	return p, ""
}

// adminSubresource names the bucket-administration subresource a request
// carries (?versioning, ?policy, ...), or "" when it carries none — the
// admin-log rigs' half of the fake's dispatch.
func adminSubresource(r *http.Request) string {
	for _, sub := range []string{"versioning", "policy", "cors", "lifecycle",
		"encryption", "website", "tagging"} {
		if r.URL.Query().Has(sub) {
			return sub
		}
	}
	if r.URL.Query().Has("publicAccessBlock") { // the wire spells PAB without hyphens
		return "public-access-block"
	}
	return ""
}

// adminLandings lists the admin subresource calls that landed, in order.
func (f *FakeS3) AdminLandings() []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Clone(f.AdminOps)
}

// serve wires the endpoint and returns its URL.
func (f *FakeS3) Serve(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.Mu.Lock()
	f.URL = srv.URL
	f.Mu.Unlock()
	return srv.URL
}

// ServeHTTP is FakeS3's request dispatch, split out of serve so a test can
// wrap it (hold one key's requests, inject faults) while every other call
// answers with the ordinary fake.
func (f *FakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	bucket, key := SplitS3Path(r.URL.Path)
	switch {
	case r.URL.Query().Get("list-type") == "2":
		if f.Tripped("LIST", bucket, r.URL.Query().Get("prefix")) {
			http.Error(w, "FakeS3: injected fault", http.StatusInternalServerError)
			return
		}
		f.list(w, r, bucket, r.URL.Query().Get("prefix"))
	case r.Method == http.MethodGet && bucket == "":
		// GET / is ListBuckets — the account-level call the split dials.
		f.listBuckets(w)
	case r.Method == http.MethodGet:
		// The SDK serializes the enum verbatim ("ENABLED"); EqualFold
		// tolerates the casing without blessing a wrong one.
		if strings.EqualFold(r.Header.Get("X-Amz-Checksum-Mode"), "ENABLED") {
			f.Mu.Lock()
			f.SawChecksumMode = true
			f.Mu.Unlock()
		}
		if f.Tripped("GET", bucket, key) {
			http.Error(w, "FakeS3: injected fault", http.StatusInternalServerError)
			return
		}
		f.getObject(w, r, bucket, key)
	case r.Method == http.MethodHead:
		if f.Tripped("HEAD", bucket, key) {
			http.Error(w, "FakeS3: injected fault", http.StatusInternalServerError)
			return
		}
		f.headObject(w, bucket, key)
	case r.Method == http.MethodPut && key == "" && bucket != "" && adminSubresource(r) == "":
		// PUT /bucket (no key, no subresource) is CreateBucket: the bucket
		// registers empty. A subresource on the same shape is an admin
		// verb (PUT /bucket?versioning=) and belongs to the admin case.
		f.Mu.Lock()
		if f.Objects[bucket] == nil {
			f.Objects[bucket] = map[string]string{}
		}
		f.Created = append(f.Created, bucket)
		f.Mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
		f.copyObject(w, r, bucket, key)
	case (r.Method == http.MethodPut || r.Method == http.MethodDelete) && adminSubresource(r) != "":
		sub := adminSubresource(r)
		if f.Tripped(r.Method, bucket, sub) {
			http.Error(w, "FakeS3: injected fault", http.StatusInternalServerError)
			return
		}
		f.Mu.Lock()
		f.AdminOps = append(f.AdminOps, r.Method+" "+sub+" "+bucket)
		f.Mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPut:
		if f.Tripped("PUT", bucket, key) {
			http.Error(w, "FakeS3: injected fault", http.StatusInternalServerError)
			return
		}
		f.putObject(w, r, bucket, key)
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		f.deleteObjects(w, r, bucket)
	default:
		http.Error(w, "FakeS3: unsupported "+r.Method, http.StatusBadRequest)
	}
}

// list answers ListObjectsV2 with the delimiter honored the way S3
// rolls a directory view up: a key whose remainder under the prefix still
// carries the delimiter is a CommonPrefix (deduplicated, in key order —
// an explicit "dir/" marker included), everything else is a Contents
// row; no delimiter lists every key flat.
func (f *FakeS3) list(w http.ResponseWriter, r *http.Request, bucket, prefix string) {
	delimiter := r.URL.Query().Get("delimiter")
	f.Mu.Lock()
	defer f.Mu.Unlock()
	prefixes := map[string]bool{}
	var contents []string
	for k := range f.Objects[bucket] {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		// A key equal to the prefix (an explicit marker listed from inside
		// its own folder) is a Contents row on real S3 — the remainder
		// carries no delimiter — and the walkers skip it by key.
		rest := k[len(prefix):]
		if i := strings.Index(rest, delimiter); delimiter != "" && i >= 0 {
			prefixes[prefix+rest[:i+len(delimiter)]] = true
			continue
		}
		contents = append(contents, k)
	}
	common := make([]string, 0, len(prefixes))
	for cp := range prefixes {
		common = append(common, cp)
	}
	sort.Strings(common)
	sort.Strings(contents)
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&b, "<Name>%s</Name><Prefix>%s</Prefix>", bucket, xmlEscape(prefix))
	fmt.Fprintf(&b, "<KeyCount>%d</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>", len(common)+len(contents))
	for _, cp := range common {
		fmt.Fprintf(&b, "<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>", xmlEscape(cp))
	}
	for _, k := range contents {
		fmt.Fprintf(&b,
			"<Contents><Key>%s</Key><LastModified>2026-01-01T00:00:00.000Z</LastModified><ETag>%s</ETag><Size>%d</Size><StorageClass>STANDARD</StorageClass></Contents>",
			xmlEscape(k), xmlEscape(f.Etags[bucket][k]), len(f.Objects[bucket][k]))
	}
	b.WriteString("</ListBucketResult>")
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, b.String())
}

// listBuckets answers GET / — the account-level ListBuckets call the
// split dials to fan an account source out per bucket (same XML shape as
// newUsageServer's).
func (f *FakeS3) listBuckets(w http.ResponseWriter) {
	f.Mu.Lock()
	names := make([]string, 0, len(f.Objects))
	for b := range f.Objects {
		names = append(names, b)
	}
	f.Mu.Unlock()
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString("<ListAllMyBucketsResult xmlns=\"http://s3.amazonaws.com/doc/2006-03-01/\">")
	b.WriteString("<Owner><ID>fake</ID><DisplayName>fake</DisplayName></Owner><Buckets>")
	for _, n := range names {
		b.WriteString("<Bucket><Name>" + n + "</Name></Bucket>")
	}
	b.WriteString("</Buckets></ListAllMyBucketsResult>")
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, b.String())
}

func (f *FakeS3) getObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	f.Mu.Lock()
	content, ok := f.Objects[bucket][key]
	etag := f.Etags[bucket][key]
	f.Mu.Unlock()
	if !ok {
		http.Error(w, "FakeS3: no such key", http.StatusNotFound)
		return
	}
	// A Range GET is answered the S3 grammar: 206 with Content-Range
	// naming the served window and the true total past the cut — the
	// preview leg's wire. Only a syntactic bytes=a-b is honored (the
	// shape the SDK sends); an empty object falls to the full body.
	if rng := r.Header.Get("Range"); rng != "" {
		var first, last int64
		if n, _ := fmt.Sscanf(rng, "bytes=%d-%d", &first, &last); n == 2 {
			total := int64(len(content))
			if first > total {
				first = total
			}
			if last >= total {
				last = total - 1
			}
			if last >= first {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("ETag", etag)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, total))
				w.WriteHeader(http.StatusPartialContent)
				io.WriteString(w, content[first:last+1])
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", etag)
	io.WriteString(w, content)
}

// headObject answers HeadObject (DownloadFile sizes the pull with it):
// same lookup as getObject, headers only.
func (f *FakeS3) headObject(w http.ResponseWriter, bucket, key string) {
	f.Mu.Lock()
	content, ok := f.Objects[bucket][key]
	etag := f.Etags[bucket][key]
	f.Mu.Unlock()
	if !ok {
		http.Error(w, "FakeS3: no such key", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
}

// xmlEscape hides an etag's quotes from the XML bodies (an etag without
// quotes stays bare — the honest shape of an unknown identity).
func xmlEscape(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (f *FakeS3) putObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	// The conditional-write grammar: If-Match lands only while the stored
	// identity still is the one the writer named — the editor guard's
	// verdict wire. Mismatch (or naming a missing key) answers the S3
	// PreconditionFailed shape the SDK deserializes and the guard classifies.
	if m := r.Header.Get("If-Match"); m != "" {
		f.Mu.Lock()
		cur, ok := f.Etags[bucket][key]
		f.Mu.Unlock()
		if !ok || (m != "*" && cur != m) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusPreconditionFailed)
			io.WriteString(w, xml.Header+
				`<Error><Code>PreconditionFailed</Code><Message>The condition specified in the If-Match header was not met</Message></Error>`)
			return
		}
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.Mu.Lock()
	f.SetLocked(bucket, key, string(body))
	etag := f.Etags[bucket][key]
	f.Mu.Unlock()
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
}

func (f *FakeS3) copyObject(w http.ResponseWriter, r *http.Request, dstBucket, dstKey string) {
	src := strings.TrimPrefix(r.Header.Get("x-amz-copy-source"), "/")
	i := strings.Index(src, "/")
	if i < 0 {
		http.Error(w, "FakeS3: malformed copy source", http.StatusBadRequest)
		return
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	content, ok := f.Objects[src[:i]][src[i+1:]]
	if !ok {
		http.Error(w, "FakeS3: no such key", http.StatusNotFound)
		return
	}
	f.SetLocked(dstBucket, dstKey, content)
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, xml.Header+`<CopyObjectResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ETag>`+xmlEscape(f.Etags[dstBucket][dstKey])+`</ETag><LastModified>2026-01-01T00:00:00.000Z</LastModified></CopyObjectResult>`)
}

func (f *FakeS3) deleteObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Object []struct {
			Key string `xml:"Key"`
		} `xml:"Object"`
	}
	if err := xml.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.Mu.Lock()
	var b strings.Builder
	b.WriteString(xml.Header + `<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, o := range req.Object {
		delete(f.Objects[bucket], o.Key)
		delete(f.Etags[bucket], o.Key)
		f.Deleted = append(f.Deleted, o.Key)
		fmt.Fprintf(&b, "<Deleted><Key>%s</Key></Deleted>", o.Key)
	}
	f.Mu.Unlock()
	b.WriteString("</DeleteResult>")
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, b.String())
}

// S3Source returns a TypeS3 data source whose client points at url — the
// shape every hermetic rig seats through SaveSource.
func S3Source(name, url string) profile.Source {
	return profile.Source{Name: name, Type: profile.TypeS3, S3: &profile.Profile{
		Name: name, Endpoint: url, Region: "us-east-1", PathStyle: true,
		AccessKeyID: "test", SecretKey: "test",
	}}
}
