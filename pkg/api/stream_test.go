package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// TestMintTokenUnique: a thousand tokens minted in a tight loop — far
// inside one clock tick on a coarse timer — are all distinct, and each
// carries its family prefix.
func TestMintTokenUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		tok := mintToken("l")
		if !strings.HasPrefix(tok, "l") {
			t.Fatalf("token %q lacks its prefix", tok)
		}
		if seen[tok] {
			t.Fatalf("mintToken repeated %q", tok)
		}
		seen[tok] = true
	}
	if mintToken("s") == mintToken("l") {
		t.Fatal("prefixes are ignored")
	}
}

// waitForTokenDone waits for the done page of one token.
func waitForTokenDone(t *testing.T, mu *sync.Mutex, pages *[]ListPage, token string) ListPage {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var last ListPage
		for _, p := range *pages {
			if p.Token == token {
				last = p
			}
		}
		mu.Unlock()
		if last.Token == token && last.Done {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("stream %s never produced a done page", token)
	return ListPage{}
}

// TestStreamTokensUniqueBackToBack pins the token law the terminal
// face's delete round found on Windows: two listings started back to
// back (a re-list riding a change nudge — the commonest pair in any
// face) must answer DIFFERENT tokens. A nanosecond stamp alone repeats
// within one clock tick; the second registration then overwrote the
// first's cancel entry and the first stream's own cleanup deleted the
// second's — the live stream could no longer be canceled — while a
// consumer that retired the first token dropped the second stream's
// pages: a listing that never landed.
func TestStreamTokensUniqueBackToBack(t *testing.T) {
	a := newTestApp(t)
	a.ctx = context.Background()
	srv := pagedXMLServer(t, 120*time.Millisecond)
	c := blackholeClient(t, srv.URL)
	mu, pages := captureListPages(t)

	t1, err := a.streamObjects(c, "b", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t2, err := a.streamObjects(c, "b", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if t1 == t2 {
		t.Fatalf("back-to-back listings answered the same token %q", t1)
	}
	// Cancel the second: it ends with a done page (no error — a canceled
	// stream ends like a finished one), its registration goes, and the
	// first is untouched and walks to completion.
	a.CancelList(t2)
	if last := waitForTokenDone(t, mu, pages, t2); last.Error != "" {
		t.Fatalf("a canceled stream reported %q", last.Error)
	}
	a.streamMu.Lock()
	_, live1 := a.streams[t1]
	_, live2 := a.streams[t2]
	a.streamMu.Unlock()
	if !live1 {
		t.Fatal("canceling the second stream retired the first's registration")
	}
	if live2 {
		t.Fatal("the canceled stream stayed registered")
	}
	if last := waitForTokenDone(t, mu, pages, t1); last.Error != "" || last.Total != 3 {
		t.Fatalf("the first stream must complete its walk: error=%q total=%d", last.Error, last.Total)
	}
}

// ListSourceObjectsStream must resolve the named source before anything
// else: unknown sources and non-S3 sources fail fast; a resolvable S3
// source proceeds to the (context-less) stream setup in tests.
func TestListSourceObjectsStreamSourceResolution(t *testing.T) {
	a := newTestApp(t)

	if _, err := a.ListSourceObjectsStream("nope", "b", ""); !errors.Is(err, profile.ErrNotFound) {
		t.Fatalf("unknown source: want ErrNotFound, got %v", err)
	}
	if err := a.SaveSource(profile.Source{Name: "box", Type: profile.TypeSFTP, Host: "h", Username: "u"}); err != nil {
		t.Fatalf("save sftp source: %v", err)
	}
	if _, err := a.ListSourceObjectsStream("box", "b", ""); err == nil || !strings.Contains(err.Error(), "not an S3 source") {
		t.Fatalf("sftp source: want not-an-S3-source error, got %v", err)
	}
	if err := a.SaveSource(s3Source("lab", "s3secret")); err != nil {
		t.Fatalf("save s3 source: %v", err)
	}
	// No Wails context in tests: resolution succeeds, the stream setup
	// stops at errNoContext — proving the source resolved by name.
	if _, err := a.ListSourceObjectsStream("lab", "b", ""); !errors.Is(err, errNoContext) {
		t.Fatalf("valid source without context: want errNoContext, got %v", err)
	}
}
