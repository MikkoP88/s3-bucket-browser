// Package apitest is the hermetic S3 endpoint every face's tests seat
// through: an in-process path-style S3 with ListObjectsV2, GetObject
// (with Range), HeadObject, PutObject (with the If-Match conditional
// grammar), CopyObject, DeleteObjects and the bucket-admin subresources —
// plus ListBuckets, DeleteBucket and the versioning wire (a bucket switched
// on through SetVersioning or PUT ?versioning keeps a timeline: every write
// is a version, a plain delete a marker, ListObjectVersions lists both, a
// version-id delete destroys exactly that entry) — so pkg/api and the
// terminal face run real transfers, edits, deletes, ladders and version
// verbs with no network and no real bucket.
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
	"time"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// FakeS3 is an in-process path-style S3 endpoint: enough of ListObjectsV2,
// GetObject, PutObject, CopyObject and DeleteObjects for an S3-sourced
// TransferCross to run hermetically (no network, no real bucket). Keys are
// stored per bucket; a key ending in "/" is an explicit folder marker.
type FakeS3 struct {
	Mu              sync.Mutex
	URL             string
	Objects         map[string]map[string]string // bucket → key → content (the live objects)
	Etags           map[string]map[string]string // bucket → key → etag (content-derived)
	Deleted         []string
	AdminOps        []string // admin subresource calls that landed, in order
	Created         []string // buckets CreateBucket (PUT /bucket) registered, in order
	SawChecksumMode bool     // some GET asked for response checksums
	// The versioning wire: the status per bucket (absent = never configured)
	// and, for a bucket switched on, its timeline in write order.
	Versioning     map[string]string    // bucket → Enabled | Suspended
	History        map[string][]Version // bucket → every version and marker, oldest first
	DeletedBuckets []string             // buckets DELETE /bucket removed, in order
	seq            int                  // mints version ids and their timestamps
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
	if f.Objects[bucket] == nil {
		f.Objects[bucket] = map[string]string{}
	}
	f.Objects[bucket][key] = content
	f.Etags[bucket][key] = etagOf(content)
}

// Version is one entry of a versioned bucket's timeline — an object version
// or a delete marker — as the wire lists it.
type Version struct {
	Key     string
	ID      string
	Content string
	Marker  bool
	LastMod time.Time
}

// versionEpoch anchors the timelines: every entry is a second apart in
// write order, so "newest" reads the same whichever road sorts by time.
var versionEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// SetVersioning turns a bucket's versioning on, suspends it or returns it
// to never configured ("") — what PUT /bucket?versioning= writes.
func (f *FakeS3) SetVersioning(bucket, status string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.Versioning == nil {
		f.Versioning = map[string]string{}
	}
	if status == "" {
		delete(f.Versioning, bucket)
		return
	}
	f.Versioning[bucket] = status
}

// AddVersion writes one object version the way a PUT on a versioned bucket
// does: the timeline grows and the live object is the newest content.
// Answers the version's id.
func (f *FakeS3) AddVersion(bucket, key, content string) string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.addVersionLocked(bucket, key, content, false)
}

// AddMarker writes one delete marker the way a plain delete on a versioned
// bucket does: the timeline grows and the live object is gone. Answers the
// marker's id.
func (f *FakeS3) AddMarker(bucket, key string) string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.addVersionLocked(bucket, key, "", true)
}

// addVersionLocked appends one timeline entry and re-derives the live
// object. Callers hold mu.
func (f *FakeS3) addVersionLocked(bucket, key, content string, marker bool) string {
	if f.History == nil {
		f.History = map[string][]Version{}
	}
	f.seq++
	id := fmt.Sprintf("v%d", f.seq)
	f.History[bucket] = append(f.History[bucket], Version{
		Key: key, ID: id, Content: content, Marker: marker,
		LastMod: versionEpoch.Add(time.Duration(f.seq) * time.Second),
	})
	if marker {
		delete(f.Objects[bucket], key)
		delete(f.Etags[bucket], key)
		return id
	}
	f.SetLocked(bucket, key, content)
	return id
}

// Versions answers a bucket's timeline as written, oldest first (a copy).
func (f *FakeS3) Versions(bucket string) []Version {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Clone(f.History[bucket])
}

// VersionIDs answers the ids of one key's timeline, oldest first.
func (f *FakeS3) VersionIDs(bucket, key string) []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	var out []string
	for _, v := range f.History[bucket] {
		if v.Key == key {
			out = append(out, v.ID)
		}
	}
	return out
}

// versionLocked answers one version's entry and whether it is a marker.
// Callers hold mu.
func (f *FakeS3) versionLocked(bucket, key, id string) (Version, bool) {
	for _, v := range f.History[bucket] {
		if v.Key == key && v.ID == id {
			return v, true
		}
	}
	return Version{}, false
}

// destroyVersionLocked removes one version or marker for good and
// re-derives the key's live object from what remains: the newest entry when
// it is a live version, nothing when it is a marker or the timeline is
// empty. Callers hold mu.
func (f *FakeS3) destroyVersionLocked(bucket, key, id string) {
	h := f.History[bucket]
	for i, v := range h {
		if v.Key == key && v.ID == id {
			f.History[bucket] = slices.Delete(h, i, i+1)
			break
		}
	}
	var live *Version
	for i := len(f.History[bucket]) - 1; i >= 0; i-- {
		v := &f.History[bucket][i]
		if v.Key != key {
			continue
		}
		if !v.Marker {
			live = v
		}
		break
	}
	if live != nil {
		f.SetLocked(bucket, key, live.Content)
		return
	}
	delete(f.Objects[bucket], key)
	delete(f.Etags[bucket], key)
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
	case r.URL.Query().Has("versions"):
		// GET /bucket?versions is ListObjectVersions — the version walks' wire.
		f.listVersions(w, bucket, r.URL.Query().Get("prefix"))
	case r.Method == http.MethodGet && bucket == "":
		// GET / is ListBuckets — the account-level call the split dials.
		f.listBuckets(w)
	case r.Method == http.MethodGet && key == "" && r.URL.Query().Has("versioning"):
		// GET /bucket?versioning is GetBucketVersioning (no object involved).
		f.getVersioning(w, bucket)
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
		f.headObject(w, r, bucket, key)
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
		body, _ := io.ReadAll(r.Body)
		f.Mu.Lock()
		f.AdminOps = append(f.AdminOps, r.Method+" "+sub+" "+bucket)
		// PUT ?versioning carries the configuration it writes; every other
		// admin verb is recorded alone (the admin-log rigs' oracle).
		if sub == "versioning" && r.Method == http.MethodPut {
			var cfg struct {
				Status string `xml:"Status"`
			}
			if xml.Unmarshal(body, &cfg) == nil && f.Objects[bucket] != nil {
				if f.Versioning == nil {
					f.Versioning = map[string]string{}
				}
				f.Versioning[bucket] = cfg.Status
			}
		}
		f.Mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete && bucket != "" && adminSubresource(r) == "":
		// DELETE /bucket is DeleteBucket (empty buckets only, S3's law);
		// with a key it is DeleteObject — a marker on a versioned bucket, a
		// version destroyed when ?versionId= names one.
		if key == "" {
			f.deleteBucket(w, bucket)
			return
		}
		f.deleteObject(w, bucket, key, r.URL.Query().Get("versionId"))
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

// getVersioning answers GET /bucket?versioning: the configuration as
// written, an empty one for a bucket that never configured it, and S3's
// own NoSuchBucket for a bucket that is gone.
func (f *FakeS3) getVersioning(w http.ResponseWriter, bucket string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	if f.Objects[bucket] == nil {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, xml.Header+`<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist</Message><BucketName>`+xmlEscape(bucket)+`</BucketName></Error>`)
		return
	}
	if st := f.Versioning[bucket]; st != "" {
		io.WriteString(w, xml.Header+`<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>`+st+`</Status></VersioningConfiguration>`)
		return
	}
	io.WriteString(w, xml.Header+`<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`)
}

// listVersions answers GET /bucket?versions — ListObjectVersions: every
// timeline entry under the prefix, keys in order and newest first within a
// key, the newest flagged IsLatest, markers as their own element.
func (f *FakeS3) listVersions(w http.ResponseWriter, bucket, prefix string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	if f.Objects[bucket] == nil {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, xml.Header+`<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist</Message><BucketName>`+xmlEscape(bucket)+`</BucketName></Error>`)
		return
	}
	byKey := map[string][]Version{}
	for _, v := range f.History[bucket] {
		if strings.HasPrefix(v.Key, prefix) {
			byKey[v.Key] = append(byKey[v.Key], v)
		}
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(xml.Header + `<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&b, "<Name>%s</Name><Prefix>%s</Prefix><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>", bucket, xmlEscape(prefix))
	for _, k := range keys {
		vs := byKey[k]
		for i := len(vs) - 1; i >= 0; i-- {
			v := vs[i]
			tag := "Version"
			if v.Marker {
				tag = "DeleteMarker"
			}
			fmt.Fprintf(&b, "<%s><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%t</IsLatest><LastModified>%s</LastModified>",
				tag, xmlEscape(v.Key), v.ID, i == len(vs)-1, v.LastMod.Format("2006-01-02T15:04:05.000Z"))
			if !v.Marker {
				fmt.Fprintf(&b, "<ETag>%s</ETag><Size>%d</Size><StorageClass>STANDARD</StorageClass>", xmlEscape(etagOf(v.Content)), len(v.Content))
			}
			fmt.Fprintf(&b, "</%s>", tag)
		}
	}
	b.WriteString("</ListVersionsResult>")
	io.WriteString(w, b.String())
}

// deleteBucket answers DELETE /bucket: S3's BucketNotEmpty while anything
// lives there (an object, a version, a marker), a bare 204 once it is gone.
func (f *FakeS3) deleteBucket(w http.ResponseWriter, bucket string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	if f.Objects[bucket] == nil {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, xml.Header+`<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist</Message><BucketName>`+xmlEscape(bucket)+`</BucketName></Error>`)
		return
	}
	if len(f.Objects[bucket]) > 0 || len(f.History[bucket]) > 0 {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, xml.Header+`<Error><Code>BucketNotEmpty</Code><Message>The bucket you tried to delete is not empty</Message><BucketName>`+xmlEscape(bucket)+`</BucketName></Error>`)
		return
	}
	delete(f.Objects, bucket)
	delete(f.Etags, bucket)
	delete(f.Versioning, bucket)
	delete(f.History, bucket)
	f.DeletedBuckets = append(f.DeletedBuckets, bucket)
	w.WriteHeader(http.StatusNoContent)
}

// deleteObject answers DELETE /bucket/key: the one version named, else a
// marker on a versioned bucket, else the object.
func (f *FakeS3) deleteObject(w http.ResponseWriter, bucket, key, versionID string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	switch {
	case versionID != "":
		f.destroyVersionLocked(bucket, key, versionID)
	case f.Versioning[bucket] == "Enabled":
		f.addVersionLocked(bucket, key, "", true)
	default:
		delete(f.Objects[bucket], key)
		delete(f.Etags[bucket], key)
	}
	f.Deleted = append(f.Deleted, key)
	w.WriteHeader(http.StatusNoContent)
}

// versionedContent answers a keyed version's content; a marker answers 405
// the way S3 does (there is nothing behind it to read).
func (f *FakeS3) versionedContent(w http.ResponseWriter, bucket, key, versionID string) (string, bool) {
	f.Mu.Lock()
	v, ok := f.versionLocked(bucket, key, versionID)
	f.Mu.Unlock()
	if !ok {
		http.Error(w, "FakeS3: no such version", http.StatusNotFound)
		return "", false
	}
	if v.Marker {
		w.Header().Set("x-amz-delete-marker", "true")
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMethodNotAllowed)
		io.WriteString(w, xml.Header+`<Error><Code>MethodNotAllowed</Code><Message>The specified method is not allowed against this resource.</Message></Error>`)
		return "", false
	}
	return v.Content, true
}

func (f *FakeS3) getObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	f.Mu.Lock()
	content, ok := f.Objects[bucket][key]
	etag := f.Etags[bucket][key]
	f.Mu.Unlock()
	if vid := r.URL.Query().Get("versionId"); vid != "" {
		if content, ok = f.versionedContent(w, bucket, key, vid); !ok {
			return
		}
		etag = etagOf(content)
	}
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
// same lookup as getObject, headers only — a ?versionId= names a version.
func (f *FakeS3) headObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	f.Mu.Lock()
	content, ok := f.Objects[bucket][key]
	etag := f.Etags[bucket][key]
	f.Mu.Unlock()
	if vid := r.URL.Query().Get("versionId"); vid != "" {
		if content, ok = f.versionedContent(w, bucket, key, vid); !ok {
			return
		}
		etag = etagOf(content)
	}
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
	// A versioned bucket writes a version: the live object is its content.
	if f.Versioning[bucket] == "Enabled" && f.Objects[bucket] != nil {
		f.addVersionLocked(bucket, key, string(body), false)
	} else {
		f.SetLocked(bucket, key, string(body))
	}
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
	if f.Versioning[dstBucket] == "Enabled" && f.Objects[dstBucket] != nil {
		f.addVersionLocked(dstBucket, dstKey, content, false)
	} else {
		f.SetLocked(dstBucket, dstKey, content)
	}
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
			Key       string `xml:"Key"`
			VersionID string `xml:"VersionId"`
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
		// The versioning wire's three roads: a named version is destroyed
		// for good, an unnamed key on a versioned bucket gains a marker,
		// anything else is the plain delete.
		switch {
		case o.VersionID != "":
			f.destroyVersionLocked(bucket, o.Key, o.VersionID)
		case f.Versioning[bucket] == "Enabled":
			f.addVersionLocked(bucket, o.Key, "", true)
		default:
			delete(f.Objects[bucket], o.Key)
			delete(f.Etags[bucket], o.Key)
		}
		f.Deleted = append(f.Deleted, o.Key)
		fmt.Fprintf(&b, "<Deleted><Key>%s</Key>", xmlEscape(o.Key))
		if o.VersionID != "" {
			fmt.Fprintf(&b, "<VersionId>%s</VersionId>", xmlEscape(o.VersionID))
		}
		b.WriteString("</Deleted>")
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
