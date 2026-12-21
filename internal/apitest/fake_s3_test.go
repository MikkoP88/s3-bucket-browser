package apitest

import (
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
