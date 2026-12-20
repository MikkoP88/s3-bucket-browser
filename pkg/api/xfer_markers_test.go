package api

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// seedMarkerTree seeds the bucket shape that broke directory copies: an
// explicit root marker ("Testi/" — what a console's "create folder"
// writes), a nested marker ("Testi/sub/"), real files under both, a
// marker-only empty folder ("Kuvat/") and a plain prefix folder with no
// marker object at all ("Plain/").
func seedMarkerTree(f *fakeS3, bucket string) {
	f.Seed(bucket, "Testi/", "")
	f.Seed(bucket, "Testi/a.txt", "alpha")
	f.Seed(bucket, "Testi/sub/", "")
	f.Seed(bucket, "Testi/sub/deep.txt", "deep")
	f.Seed(bucket, "Kuvat/", "")
	f.Seed(bucket, "Plain/f.txt", "f")
	f.Seed(bucket, "root.txt", "r")
}

// markerDirs is a multi-folder selection off the seeded bucket: one folder
// with explicit markers, one marker-only empty folder, one plain prefix.
var markerDirs = []XferItem{
	{Source: "marks", Bucket: "src", Key: "Testi/", IsDir: true},
	{Source: "marks", Bucket: "src", Key: "Kuvat/", IsDir: true},
	{Source: "marks", Bucket: "src", Key: "Plain/", IsDir: true},
}

// newMarkerApp boots an app whose "marks" data source is a fake S3
// endpoint seeded with seedMarkerTree's bucket shape.
func newMarkerApp(t *testing.T, extraBuckets ...string) (*App, *fakeS3) {
	t.Helper()
	a := newTestApp(t)
	a.Startup(context.Background())
	f := newFakeS3(append([]string{"src"}, extraBuckets...)...)
	seedMarkerTree(f, "src")
	if err := a.SaveSource(fakeS3Source("marks", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	return a, f
}

// wantKeys pins a bucket's exact live key set (sorted).
func wantKeys(t *testing.T, f *fakeS3, bucket string, want ...string) {
	t.Helper()
	if got := f.Keys(bucket); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("bucket %s keys = %v, want %v", bucket, got, want)
	}
}

// remoteTreeSource builds a TypeLocal (remote-kind engine) source over a
// seeded tree: docs/a.md, docs/nested/b.md, empty/.
func remoteTreeSource(t *testing.T, name string) (profile.Source, string) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"docs/nested", "empty"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "nested", "b.md"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	return profile.Source{Name: name, Type: profile.TypeLocal, LocalRoot: root}, root
}

// The reported scenario end to end: multiple S3 folders (one carrying
// explicit markers) plus a loose file, pasted into a local directory.
// Markers must become directories — never files, never failures — and a
// second paste over the finished tree stays clean too.
func TestTransferCrossS3FolderMarkersToLocal(t *testing.T) {
	a, _ := newMarkerApp(t)
	items := append(append([]XferItem(nil), markerDirs...),
		XferItem{Source: "marks", Bucket: "src", Key: "root.txt", Size: 1})
	dest := XferDest{Kind: "local", Dir: t.TempDir()}

	ji := mustXfer(t, a, items, nil, dest, PolicyOverwrite, false)
	if ji.Status != JobDone || ji.FailedFiles != 0 || ji.TotalFiles != 4 || ji.TotalBytes != 11 {
		t.Fatalf("job = %+v", ji)
	}
	mustExist(t, filepath.Join(dest.Dir, "Testi"), true)
	if got := read(t, filepath.Join(dest.Dir, "Testi", "a.txt")); got != "alpha" {
		t.Fatalf("Testi/a.txt = %q", got)
	}
	mustExist(t, filepath.Join(dest.Dir, "Testi", "sub"), true)
	if got := read(t, filepath.Join(dest.Dir, "Testi", "sub", "deep.txt")); got != "deep" {
		t.Fatalf("Testi/sub/deep.txt = %q", got)
	}
	mustExist(t, filepath.Join(dest.Dir, "Kuvat"), true)
	if ents, err := os.ReadDir(filepath.Join(dest.Dir, "Kuvat")); err != nil || len(ents) != 0 {
		t.Fatalf("marker-only Kuvat must materialize as an empty folder, got %d entries (err %v)", len(ents), err)
	}
	if got := read(t, filepath.Join(dest.Dir, "Plain", "f.txt")); got != "f" {
		t.Fatalf("Plain/f.txt = %q", got)
	}
	if got := read(t, filepath.Join(dest.Dir, "root.txt")); got != "r" {
		t.Fatalf("root.txt = %q", got)
	}

	// Pasting over the finished tree again: still zero failures.
	ji = mustXfer(t, a, items, nil, dest, PolicyOverwrite, false)
	if ji.Status != JobDone || ji.FailedFiles != 0 {
		t.Fatalf("second paste = %+v", ji)
	}
}

// Same selection into a remote (engine) destination: directories are
// materialized as real directories and the files land inside them.
func TestTransferCrossS3FolderMarkersToRemote(t *testing.T) {
	a, _ := newMarkerApp(t)
	vaultSrc, vaultRoot := emptyLocalSource(t, "vault")
	if err := a.SaveSource(vaultSrc); err != nil {
		t.Fatal(err)
	}

	ji := mustXfer(t, a, markerDirs, nil,
		XferDest{Kind: "remote", Source: "vault", Dir: "/"}, PolicyOverwrite, false)
	if ji.Status != JobDone || ji.FailedFiles != 0 || ji.TotalFiles != 3 {
		t.Fatalf("job = %+v", ji)
	}
	if got := read(t, filepath.Join(vaultRoot, "Testi", "sub", "deep.txt")); got != "deep" {
		t.Fatalf("Testi/sub/deep.txt = %q", got)
	}
	mustExist(t, filepath.Join(vaultRoot, "Kuvat"), true)
	if got := read(t, filepath.Join(vaultRoot, "Plain", "f.txt")); got != "f" {
		t.Fatalf("Plain/f.txt = %q", got)
	}
}

// S3 → S3 both ways: the same source on both sides streams server-side
// CopyObject, different sources stream Get → Put. Neither may write an
// object at the folder's own key.
func TestTransferCrossS3FolderMarkersToS3(t *testing.T) {
	a, f := newMarkerApp(t, "dst", "dst2")
	if err := a.SaveSource(fakeS3Source("marks2", f.URL)); err != nil {
		t.Fatal(err)
	}

	ji := mustXfer(t, a, markerDirs, nil,
		XferDest{Kind: "s3", Source: "marks", Bucket: "dst"}, PolicyOverwrite, false)
	if ji.Status != JobDone || ji.FailedFiles != 0 || ji.TotalFiles != 3 {
		t.Fatalf("server-side copy job = %+v", ji)
	}
	wantKeys(t, f, "dst", "Plain/f.txt", "Testi/a.txt", "Testi/sub/deep.txt")

	ji = mustXfer(t, a, markerDirs, nil,
		XferDest{Kind: "s3", Source: "marks2", Bucket: "dst2"}, PolicyOverwrite, false)
	if ji.Status != JobDone || ji.FailedFiles != 0 {
		t.Fatalf("streamed copy job = %+v", ji)
	}
	wantKeys(t, f, "dst2", "Plain/f.txt", "Testi/a.txt", "Testi/sub/deep.txt")
}

// Moving the marker-carrying selection out of S3: the copy is clean and
// the delete removes every key of the moved items — markers included —
// while unselected keys stay.
func TestTransferCrossS3FolderMarkersMove(t *testing.T) {
	a, f := newMarkerApp(t)
	dest := XferDest{Kind: "local", Dir: t.TempDir()}

	ji := mustXfer(t, a, markerDirs, nil, dest, PolicyOverwrite, true)
	if ji.Status != JobDone || ji.FailedFiles != 0 || ji.TotalFiles != 3 {
		t.Fatalf("move job = %+v", ji)
	}
	wantKeys(t, f, "src", "root.txt") // only the unselected file remains
	deleted := f.DeletedKeys()
	for _, k := range []string{"Testi/", "Testi/a.txt", "Testi/sub/", "Testi/sub/deep.txt", "Kuvat/", "Plain/f.txt"} {
		if !slices.Contains(deleted, k) {
			t.Errorf("key %q was not deleted on move (deleted: %v)", k, deleted)
		}
	}
	mustExist(t, filepath.Join(dest.Dir, "Testi", "sub", "deep.txt"), false)
	mustExist(t, filepath.Join(dest.Dir, "Kuvat"), true)
}

// The class-level invariant, swept across every source kind (S3 with
// explicit folder markers, remote engine tree, local pane tree) × every
// destination kind (local, S3, remote): no planned file may land ON a
// directory path — neither exactly on it nor where a directory's parent
// chain needs it. That is precisely the "is a directory" failure shape.
func TestPlanNeverPlansAFileOnADirectoryPath(t *testing.T) {
	a, _ := newMarkerApp(t)
	treeSrc, _ := remoteTreeSource(t, "tree")
	if err := a.SaveSource(treeSrc); err != nil {
		t.Fatal(err)
	}
	vaultSrc, _ := emptyLocalSource(t, "vault")
	if err := a.SaveSource(vaultSrc); err != nil {
		t.Fatal(err)
	}

	// Local-pane tree: a.txt, sub/b.bin, empty/.
	pane := t.TempDir()
	for _, d := range []string{"sub", "empty"} {
		if err := os.MkdirAll(filepath.Join(pane, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pane, "a.txt"), []byte("aaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pane, "sub", "b.bin"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	sides := map[string]xferDestSide{
		"local":  mustResolveDest(t, a, XferDest{Kind: "local", Dir: t.TempDir()}),
		"s3":     mustResolveDest(t, a, XferDest{Kind: "s3", Source: "marks", Bucket: "dst"}),
		"remote": mustResolveDest(t, a, XferDest{Kind: "remote", Source: "vault", Dir: "/"}),
	}
	cases := []struct {
		name       string
		items      []XferItem
		localPaths []string
		files      int // planned file copies
	}{
		{"s3 markers", markerDirs, nil, 3},
		{"remote tree", []XferItem{
			{Source: "tree", Key: "/docs/", IsDir: true},
			{Source: "tree", Key: "/empty/", IsDir: true},
		}, nil, 2},
		{"local pane", nil, []string{pane}, 2},
	}
	for _, c := range cases {
		for name, side := range sides {
			plan, err := a.planXfer(ctx, c.items, c.localPaths, side)
			if err != nil {
				t.Fatalf("%s → %s: planXfer: %v", c.name, name, err)
			}
			if len(plan.files) != c.files {
				t.Errorf("%s → %s: planned %d files, want %d", c.name, name, len(plan.files), c.files)
			}
			sep := "/"
			if side.kind == "local" {
				sep = string(filepath.Separator)
			}
			dirs := map[string]bool{}
			for _, d := range plan.emptyDirs {
				dirs[d] = true
			}
			for _, fl := range plan.files {
				if dirs[fl.dstPath] {
					t.Errorf("%s → %s: file %q is planned onto directory path %q",
						c.name, name, fl.srcPath, fl.dstPath)
					continue
				}
				for d := range dirs {
					if strings.HasPrefix(d, fl.dstPath+sep) {
						t.Errorf("%s → %s: file %q → %q sits where directory %q must exist",
							c.name, name, fl.srcPath, fl.dstPath, d)
					}
				}
			}
		}
	}

	// Deterministic spot-check of the S3-marker plan against a local
	// destination: exactly the three real files, under their folders.
	plan, err := a.planXfer(ctx, markerDirs, nil, sides["local"])
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(plan.files))
	for i, fl := range plan.files {
		got[i] = fl.dstPath
	}
	sort.Strings(got)
	want := []string{
		filepath.Join(sides["local"].dir, "Plain", "f.txt"),
		filepath.Join(sides["local"].dir, "Testi", "a.txt"),
		filepath.Join(sides["local"].dir, "Testi", "sub", "deep.txt"),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("planned local dstPaths = %v, want %v", got, want)
	}
}

// mustResolveDest resolves one write side for the plan-level matrix.
func mustResolveDest(t *testing.T, a *App, d XferDest) xferDestSide {
	t.Helper()
	side, err := a.resolveXferDest(d)
	if err != nil {
		t.Fatalf("resolveXferDest(%+v): %v", d, err)
	}
	return side
}
