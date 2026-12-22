package apitest

import (
	"encoding/xml"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The fake's own law: CreateBucket and the bucket-admin PUTs share one
// request shape (PUT /bucket, no key) and are told apart by the
// subresource alone — a CreateBucket case that swallowed ?versioning=
// silenced every admin PUT the service's log pins listen for.
func TestCreateBucketAndAdminPutsDisambiguate(t *testing.T) {
	f := NewFakeS3("docs")
	url := f.Serve(t)
	do := func(method, path string) {
		t.Helper()
		req, err := http.NewRequest(method, url+path, strings.NewReader(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s = %d, want 200", method, path, resp.StatusCode)
		}
	}
	do("PUT", "/docs?versioning=")
	do("PUT", "/fresh")
	do("PUT", "/docs?publicAccessBlock=")
	do("DELETE", "/docs?tagging")
	if got := f.AdminLandings(); !slices.Equal(got, []string{"PUT versioning docs", "PUT public-access-block docs", "DELETE tagging docs"}) {
		t.Fatalf("the admin verbs must land as admin ops, got %v", got)
	}
	if got := f.Created; !slices.Equal(got, []string{"fresh"}) || !f.HasBucket("fresh") || len(f.Keys("fresh")) != 0 {
		t.Fatalf("only the bare PUT /bucket is CreateBucket, got %v", got)
	}
}

// The versioning wire's law, end to end over plain HTTP: the status reads
// as written (an empty configuration for a bucket that never configured
// it, NoSuchBucket for one that is gone), PUT ?versioning writes it, the
// listing lists the timeline newest-first with the markers as their own
// entries, a plain delete on a versioned bucket makes a marker (the object
// leaves the ordinary listing, its versions stay), a version-id delete
// destroys exactly that entry and promotes what remains, a marker answers
// a GET the way S3 does, and DeleteBucket refuses anything that lives.
func TestVersioningWire(t *testing.T) {
	f := NewFakeS3("docs")
	url := f.Serve(t)
	do := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, url+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, body := do("GET", "/docs?versioning", ""); code != 200 || !strings.Contains(body, "<VersioningConfiguration") || strings.Contains(body, "Status") {
		t.Fatalf("never configured must answer an empty configuration, got %d %s", code, body)
	}
	if code, body := do("GET", "/nowhere?versioning", ""); code != 404 || !strings.Contains(body, "NoSuchBucket") {
		t.Fatalf("a missing bucket must answer NoSuchBucket, got %d %s", code, body)
	}
	if code, _ := do("PUT", "/docs?versioning=", `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Enabled</Status></VersioningConfiguration>`); code != 200 {
		t.Fatalf("PUT ?versioning = %d, want 200", code)
	}
	if code, body := do("GET", "/docs?versioning", ""); code != 200 || !strings.Contains(body, "<Status>Enabled</Status>") {
		t.Fatalf("the status must read back Enabled, got %d %s", code, body)
	}

	// The timeline: two writes, a plain delete (a marker), a third write.
	do("PUT", "/docs/a.txt", "one")
	do("PUT", "/docs/a.txt", "two")
	if code, _ := do("DELETE", "/docs/a.txt", ""); code != 204 {
		t.Fatalf("DELETE object = %d, want 204", code)
	}
	do("PUT", "/docs/a.txt", "three")
	ids := f.VersionIDs("docs", "a.txt")
	if len(ids) != 4 {
		t.Fatalf("the timeline must hold two versions, a marker and a third version, got %v", ids)
	}
	_, body := do("GET", "/docs?versions&prefix=a.txt", "")
	if !strings.Contains(body, "<IsLatest>true</IsLatest>") || strings.Count(body, "<DeleteMarker>") != 1 ||
		strings.Count(body, "<Version>") != 3 || !strings.Contains(body, "<Size>5</Size>") {
		t.Fatalf("ListObjectVersions must list three versions and one marker newest first, got %s", body)
	}
	if strings.Index(body, "v4") > strings.Index(body, "v3") || strings.Index(body, "v3") > strings.Index(body, "v2") {
		t.Fatalf("the listing must be newest first, got %s", body)
	}
	if got := f.Keys("docs"); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("the live object must be the third write, got %v", got)
	}
	if code, body := do("GET", "/docs/a.txt?versionId=v2", ""); code != 200 || body != "two" {
		t.Fatalf("a version GET must serve that version's bytes, got %d %q", code, body)
	}
	if code, _ := do("GET", "/docs/a.txt?versionId=v3", ""); code != 405 {
		t.Fatalf("a marker GET must answer 405, got %d", code)
	}

	// A version-id delete destroys exactly that entry and promotes the rest.
	if code, _ := do("DELETE", "/docs/a.txt?versionId=v4", ""); code != 204 {
		t.Fatalf("DELETE version = %d, want 204", code)
	}
	if ids := f.VersionIDs("docs", "a.txt"); !slices.Equal(ids, []string{"v1", "v2", "v3"}) {
		t.Fatalf("only v4 must be gone, got %v", ids)
	}
	if got := f.Keys("docs"); len(got) != 0 {
		t.Fatalf("a marker on top means no live object, got %v", got)
	}
	// RemoveObjects with version ids: the marker goes, the older version
	// becomes live again.
	if code, _ := do("POST", "/docs?delete", xml.Header+`<Delete xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Object><Key>a.txt</Key><VersionId>v3</VersionId></Object><Object><Key>a.txt</Key><VersionId>v1</VersionId></Object></Delete>`); code != 200 {
		t.Fatalf("POST ?delete = %d, want 200", code)
	}
	if ids := f.VersionIDs("docs", "a.txt"); !slices.Equal(ids, []string{"v2"}) {
		t.Fatalf("v3 and v1 must be gone, got %v", ids)
	}
	if _, body := do("GET", "/docs/a.txt", ""); body != "two" {
		t.Fatalf("v2 must be the live object again, got %q", body)
	}
	if del := f.DeletedKeys(); len(del) != 4 {
		t.Fatalf("every delete road records its key, got %v", del)
	}

	// DeleteBucket: anything living refuses; empty removes the bucket.
	if code, body := do("DELETE", "/docs", ""); code != 409 || !strings.Contains(body, "BucketNotEmpty") {
		t.Fatalf("a bucket with a version must refuse, got %d %s", code, body)
	}
	do("POST", "/docs?delete", xml.Header+`<Delete xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Object><Key>a.txt</Key><VersionId>v2</VersionId></Object></Delete>`)
	if code, _ := do("DELETE", "/docs", ""); code != 204 || f.HasBucket("docs") {
		t.Fatalf("an empty bucket must be removed, got %d has=%v", code, f.HasBucket("docs"))
	}
	if got := f.DeletedBuckets; !slices.Equal(got, []string{"docs"}) {
		t.Fatalf("the removed bucket must be recorded, got %v", got)
	}
	if code, _ := do("DELETE", "/docs", ""); code != 404 {
		t.Fatalf("a missing bucket must answer NoSuchBucket, got %d", code)
	}
}
