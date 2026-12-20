// transfer_dest_test.go: the destination contract. Every job carries
// where its bytes land in the navigation grammar (typed XferDest, not the
// human To label), stamped at each entry point before the worker spawns —
// and a retried job restamps its own dest, because retry re-enters the
// same entry points.
package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUploadJobCarriesDest pins the upload stamp: the view source, the
// bucket and the key-grammar prefix (dirPrefix — trailing slash, empty
// at the bucket root), never the human label.
func TestUploadJobCarriesDest(t *testing.T) {
	a := newTestApp(t)
	a.Startup(context.Background())

	f := newFakeS3("up")
	if err := a.SaveSource(fakeS3Source("upsrc", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	if err := a.SetViewSource("upsrc"); err != nil {
		t.Fatal(err)
	}
	paths := writeFiles(t, t.TempDir(), "pic.jpg", "clip.mp4")

	id, err := a.Upload(paths, "up", "photos/", PolicyOverwrite, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ji := waitXferJob(t, a, id)
	if want := (XferDest{Kind: "s3", Source: "upsrc", Bucket: "up", Dir: "photos/"}); ji.Dest != want {
		t.Fatalf("dest = %+v, want %+v", ji.Dest, want)
	}

	// The bucket root uploads to the empty prefix, not "/".
	_, ji = mustUpload(t, a, paths, "up", PolicyOverwrite)
	if want := (XferDest{Kind: "s3", Source: "upsrc", Bucket: "up", Dir: ""}); ji.Dest != want {
		t.Fatalf("root dest = %+v, want %+v", ji.Dest, want)
	}
}

// TestDownloadJobCarriesDest pins the download stamp: the local folder
// exactly as the entry received it.
func TestDownloadJobCarriesDest(t *testing.T) {
	a := newTestApp(t)
	a.Startup(context.Background())

	f := newFakeS3("dn")
	f.Seed("dn", "a.txt", "body")
	if err := a.SaveSource(fakeS3Source("dnsrc", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	if err := a.SetViewSource("dnsrc"); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	id, err := a.Download("dn", []DownloadItem{{Key: "a.txt", Size: 4}}, dest, PolicyOverwrite, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ji := waitXferJob(t, a, id)
	if want := (XferDest{Kind: "local", Dir: dest}); ji.Dest != want {
		t.Fatalf("dest = %+v, want %+v", ji.Dest, want)
	}
}

// TestDownloadLocalOverrideLaw pins the DownloadItem.Local contract: a
// relative name lands FLAT in the destination folder (the DownloadRefs
// law — a file under any key sits directly in destDir), while an
// anchored override is refused before any job starts — the containment
// law would nest it segment by segment under destDir and settle "done"
// with the file nowhere the caller looks (the re-seated TUI shipped its
// destination path here and found its bytes under dest/C_/…).
func TestDownloadLocalOverrideLaw(t *testing.T) {
	a := newTestApp(t)
	a.Startup(context.Background())

	f := newFakeS3("dl")
	f.Seed("dl", "sub/f.txt", "body")
	if err := a.SaveSource(fakeS3Source("dlsrc", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	if err := a.SetViewSource("dlsrc"); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	for _, anchored := range []string{`C:\dest\f.txt`, "/dest/f.txt", `\\host\share\f.txt`} {
		_, err := a.Download("dl", []DownloadItem{{Key: "sub/f.txt", Size: 4, Local: anchored}}, dest, PolicyOverwrite, 0, nil)
		if err == nil || !strings.Contains(err.Error(), "relative to the destination") {
			t.Fatalf("anchored Local %q must be refused by name, got %v", anchored, err)
		}
	}
	if jobs := a.ActiveTransfers(); len(jobs) != 0 {
		t.Fatalf("a refused download must start no job, got %+v", jobs)
	}
	id, err := a.Download("dl", []DownloadItem{{Key: "sub/f.txt", Size: 4, Local: "f.txt"}}, dest, PolicyOverwrite, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitXferJob(t, a, id)
	body, err := os.ReadFile(filepath.Join(dest, "f.txt"))
	if err != nil || string(body) != "body" {
		t.Fatalf("a relative Local must land flat in dest: %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "sub")); !os.IsNotExist(err) {
		t.Fatalf("a file's key prefix must not nest under dest: %v", err)
	}
}

// TestTransferCrossCarriesDest pins the cross-transfer stamp: the caller's
// XferDest rides the row verbatim — remote and local alike.
func TestTransferCrossCarriesDest(t *testing.T) {
	a := newTestApp(t)
	a.Startup(context.Background())

	srcSrc, srcRoot := emptyLocalSource(t, "origin")
	if err := a.SaveSource(srcSrc); err != nil {
		t.Fatal(err)
	}
	vaultSrc, _ := emptyLocalSource(t, "vault")
	if err := a.SaveSource(vaultSrc); err != nil {
		t.Fatal(err)
	}
	paths := writeFiles(t, srcRoot, "a.txt", "b.txt")

	remoteDest := XferDest{Kind: "remote", Source: "vault", Dir: "/"}
	id, err := a.TransferCross([]XferItem{{Source: "origin", Key: "/a.txt", Size: int64(len("content of a.txt"))}}, nil, remoteDest, PolicyOverwrite, 0, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	ji := waitXferJob(t, a, id)
	if ji.Dest != remoteDest {
		t.Fatalf("remote dest = %+v, want %+v verbatim", ji.Dest, remoteDest)
	}

	localDest := XferDest{Kind: "local", Dir: t.TempDir()}
	id, err = a.TransferCross(nil, []string{paths[1]}, localDest, PolicyOverwrite, 0, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	ji = waitXferJob(t, a, id)
	if ji.Dest != localDest {
		t.Fatalf("local dest = %+v, want %+v verbatim", ji.Dest, localDest)
	}
}

// TestRetryRestampsDest pins the recovery shape: a retried job re-enters
// the same entry point, so its own row carries the same destination.
func TestRetryRestampsDest(t *testing.T) {
	a := newTestApp(t)
	a.Startup(context.Background())
	retryTuning(t, a)

	f := newFakeS3("up")
	if err := a.SaveSource(fakeS3Source("upsrc", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	if err := a.SetViewSource("upsrc"); err != nil {
		t.Fatal(err)
	}
	paths := writeFiles(t, t.TempDir(), "good.txt", "bad.txt")
	f.Fault("PUT", "up", "bad.txt", 1)

	id, ji := mustUpload(t, a, paths, "up", PolicyOverwrite)
	if ji.Status != JobError || ji.Dest.Dir != "" {
		t.Fatalf("job = %+v, want a failed upload at the bucket root", ji)
	}
	nid, err := a.RetryTransfer(id)
	if err != nil {
		t.Fatal(err)
	}
	ji2 := waitXferJob(t, a, nid)
	if ji2.Dest != ji.Dest {
		t.Fatalf("retry dest = %+v, want the original %+v", ji2.Dest, ji.Dest)
	}
}
