package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func entry(name, content string) Entry {
	s := sha256.Sum256([]byte(content))
	return Entry{Name: name, SHA256: hex.EncodeToString(s[:]), Size: int64(len(content))}
}

func TestParseManifest(t *testing.T) {
	e := entry("docs/a.pdf", "a")
	good := `{"files":[{"name":"docs/a.pdf","sha256":"` + e.SHA256 + `","size":1,"metadata":{"kind":"doc"},"external":true}]}`
	m, err := ParseManifest([]byte(good))
	if err != nil || len(m.Files) != 1 || !m.Files[0].External {
		t.Fatalf("%v %+v", err, m)
	}
	for name, bad := range map[string]string{
		"dot-dot":  `{"files":[{"name":"../a","sha256":"` + e.SHA256 + `","size":1}]}`,
		"twice":    `{"files":[{"name":"a","sha256":"` + e.SHA256 + `","size":1},{"name":"a","sha256":"` + e.SHA256 + `","size":1}]}`,
		"sha":      `{"files":[{"name":"a","sha256":"ABC","size":1}]}`,
		"negative": `{"files":[{"name":"a","sha256":"` + e.SHA256 + `","size":-1}]}`,
		"meta key": `{"files":[{"name":"a","sha256":"` + e.SHA256 + `","size":1,"metadata":{"Bad Key":"x"}}]}`,
		"unknown":  `{"files":[],"extra":1}`,
	} {
		if _, err := ParseManifest([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func readAll(r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

func TestVerifier(t *testing.T) {
	e := entry("a", "hello")
	if err := readAll(NewVerifier(strings.NewReader("hello"), e, "src")); err != nil {
		t.Fatal(err)
	}
	var mm *MismatchError
	for name, content := range map[string]string{"short": "hell", "long": "hello!", "other": "jello"} {
		err := readAll(NewVerifier(strings.NewReader(content), e, "src"))
		if !errors.As(err, &mm) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The wrong last bytes are never handed on.
	var out bytes.Buffer
	_, err := io.Copy(&out, NewVerifier(strings.NewReader("jello"), e, "src"))
	if err == nil || out.Len() == 5 {
		t.Fatalf("handed on %q, %v", out.String(), err)
	}
	if err := readAll(NewVerifier(strings.NewReader(""), entry("e", ""), "src")); err != nil {
		t.Fatalf("empty file: %v", err)
	}
}

func TestFolderSourceStaysInside(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := Verify(ctx, Folder{Path: dir}, entry("a.txt", "hello")); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, Folder{Path: dir}, entry("../outside", "x")); err == nil {
		t.Fatal("left the folder")
	}
	if err := Verify(ctx, FS{FS: fstest.MapFS{"a": {Data: []byte("x")}}, Label: "embedded"}, entry("a", "y")); err == nil {
		t.Fatal("embedded mismatch passed")
	}
}

func seeded(t *testing.T) (*Memory, []Entry, map[string]string) {
	t.Helper()
	contents := map[string]string{"a": "alpha", "b": "beta", "c": "gamma"}
	var wanted []Entry
	for _, n := range []string{"a", "b", "c"} {
		wanted = append(wanted, entry(n, contents[n]))
	}
	m := &Memory{Name: "t"}
	m.Set(MarkerKey, []byte(`{"environment":"testing"}`))
	m.Set("p/"+wanted[0].SHA256, []byte("alpha"))         // kept
	m.Set("p/"+wanted[1].SHA256, []byte("BETA"))          // damaged: replaced
	m.Set("p/"+entry("old", "old").SHA256, []byte("old")) // no seed names it
	m.Set("p/notes.txt", []byte("not content-addressed")) // kept by prune
	m.Set("other/"+entry("x", "x").SHA256, []byte("x"))   // outside the prefix
	return m, wanted, contents
}

func open(contents map[string]string) func(context.Context, Entry) (io.ReadCloser, string, error) {
	return func(_ context.Context, e Entry) (io.ReadCloser, string, error) {
		return io.NopCloser(strings.NewReader(contents[e.Name])), "test", nil
	}
}

func TestPlanModes(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		mode                                     Mode
		keep, upload, replace, delete, untouched int
	}{
		{Prune, 1, 1, 1, 1, 1},
		{Relink, 1, 1, 1, 0, 2},
		{Wipe, 0, 3, 0, 4, 0},
	} {
		t.Run(string(c.mode), func(t *testing.T) {
			m, wanted, contents := seeded(t)
			p, err := BuildPlan(ctx, m, "p/", c.mode, wanted, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Keep) != c.keep || len(p.Upload) != c.upload || len(p.Replace) != c.replace || len(p.Delete) != c.delete || int(p.Untouched) != c.untouched {
				t.Fatalf("keep %d upload %d replace %d delete %d untouched %d", len(p.Keep), len(p.Upload), len(p.Replace), len(p.Delete), p.Untouched)
			}
			if err := Apply(ctx, m, p, open(contents), nil); err != nil {
				t.Fatal(err)
			}
			for _, e := range wanted {
				got, ok := m.Get("p/" + e.SHA256)
				if !ok || string(got) != contents[e.Name] {
					t.Errorf("%s: %q %v", e.Name, got, ok)
				}
			}
			if _, ok := m.Get(MarkerKey); !ok {
				t.Error("the marker was deleted")
			}
			if _, ok := m.Get("other/" + entry("x", "x").SHA256); !ok {
				t.Error("an object outside the prefix was deleted")
			}
			again, err := BuildPlan(ctx, m, "p/", Relink, wanted, nil)
			if err != nil || len(again.Upload)+len(again.Replace) != 0 || len(again.Keep) != 3 {
				t.Fatalf("after apply: %+v %v", again, err)
			}
			if again.Fingerprint == p.Fingerprint {
				t.Error("the fingerprint did not change with the store")
			}
		})
	}
}

func TestApplyRefusesWrongContent(t *testing.T) {
	ctx := context.Background()
	m, wanted, contents := seeded(t)
	p, err := BuildPlan(ctx, m, "p/", Relink, wanted, nil)
	if err != nil {
		t.Fatal(err)
	}
	contents["c"] = "not gamma"
	var mm *MismatchError
	if err := Apply(ctx, m, p, open(contents), nil); !errors.As(err, &mm) {
		t.Fatalf("%v", err)
	}
	if _, ok := m.Get("p/" + wanted[2].SHA256); ok {
		t.Fatal("the wrong content was stored")
	}
}

func TestApplyNeverDeletesTheMarker(t *testing.T) {
	m := &Memory{Name: "t"}
	m.Set(MarkerKey, []byte("{}"))
	err := Apply(context.Background(), m, Plan{Mode: Prune, Delete: []Item{{Key: MarkerKey}}}, nil, nil)
	if err == nil {
		t.Fatal("deleted the marker")
	}
	if _, ok := m.Get(MarkerKey); !ok {
		t.Fatal("marker gone")
	}
}

func TestPlanRefusesBadPrefixAndMode(t *testing.T) {
	for _, p := range []string{"p", "/p/", "../p/", "p//"} {
		if _, err := BuildPlan(context.Background(), &Memory{}, p, Prune, nil, nil); err == nil {
			t.Errorf("prefix %q accepted", p)
		}
	}
	if _, err := ParseMode("delete-all"); err == nil {
		t.Error("mode accepted")
	}
}
