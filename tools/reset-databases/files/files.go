// Package files keeps a project's seed files in an object store, each under the sha256 of its content, and
// checks every file against a manifest before it is stored: a file from the binary or from an outside source
// (a folder, an S3 location) whose size or sha256 differs from its manifest entry is refused.
package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"sync"
	"time"
)

// MarkerKey is the object that carries the store's environment marker. A reset never deletes it.
const MarkerKey = ".dxlib-reset-environment-marker.json"

// Entry is one file of a manifest.
type Entry struct {
	// Name is the file's path in its source, with / between folders.
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// ContentType and Metadata are stored with the object.
	ContentType string            `json:"content_type,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	// External files come from the outside source named in the settings, the others from the binary.
	External bool `json:"external,omitempty"`
}

// Manifest lists the files of a seed set.
type Manifest struct {
	Files []Entry `json:"files"`
}

var (
	shaPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	metaPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// ParseManifest reads a manifest and checks every entry.
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("files: reading the manifest: %w", err)
	}
	seen := map[string]bool{}
	for i, e := range m.Files {
		switch {
		case e.Name == "" || !fs.ValidPath(e.Name) || e.Name == ".":
			return Manifest{}, fmt.Errorf("files: manifest entry %d: name %q must be a relative path without . or .. parts", i+1, e.Name)
		case seen[e.Name]:
			return Manifest{}, fmt.Errorf("files: manifest entry %d: %s is listed twice", i+1, e.Name)
		case !shaPattern.MatchString(e.SHA256):
			return Manifest{}, fmt.Errorf("files: manifest entry %s: sha256 %q must be 64 lower-case hex digits", e.Name, e.SHA256)
		case e.Size < 0:
			return Manifest{}, fmt.Errorf("files: manifest entry %s: size %d is negative", e.Name, e.Size)
		}
		for k := range e.Metadata {
			if !metaPattern.MatchString(k) {
				return Manifest{}, fmt.Errorf("files: manifest entry %s: metadata key %q must be lower-case letters, digits or -", e.Name, k)
			}
		}
		seen[e.Name] = true
	}
	return m, nil
}

// Key is where a file with this sha256 is stored.
func Key(prefix, sha string) string { return prefix + sha }

// Object is one object of a store.
type Object struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// Store is an object store. List returns every object whose key starts with the prefix.
type Store interface {
	Describe() string
	List(ctx context.Context, prefix string) ([]Object, error)
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Put stores exactly e.Size bytes from r, with e's content type and metadata.
	Put(ctx context.Context, key string, r io.Reader, e Entry) error
	Delete(ctx context.Context, key string) error
}

// Source is where a file of a manifest is read from.
type Source interface {
	Describe() string
	Open(ctx context.Context, name string) (io.ReadCloser, error)
}

// FS reads the files of an fs.FS, such as the project's embed.FS.
type FS struct {
	FS    fs.FS
	Label string
}

// Describe names the files.
func (s FS) Describe() string { return s.Label }

// Open opens a file.
func (s FS) Open(_ context.Context, name string) (io.ReadCloser, error) { return s.FS.Open(name) }

// Folder reads the files under a folder; a name cannot leave it, also through a link.
type Folder struct{ Path string }

// Describe names the folder.
func (s Folder) Describe() string { return "folder " + s.Path }

// Open opens a file under the folder.
func (s Folder) Open(_ context.Context, name string) (io.ReadCloser, error) {
	root, err := os.OpenRoot(s.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(name)
}

// StoreSource reads the files of an object store under a prefix.
type StoreSource struct {
	Store  Store
	Prefix string
}

// Describe names the store and the prefix.
func (s StoreSource) Describe() string { return s.Store.Describe() + " under " + s.Prefix }

// Open opens the object prefix+name.
func (s StoreSource) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	return s.Store.Open(ctx, s.Prefix+name)
}

// MismatchError is a file whose content is not what its manifest entry says.
type MismatchError struct {
	Source, Name string
	Want, Got    string
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("%s in %s: the manifest says %s, the file is %s; refused, nothing was changed. Put the right file there, or correct the manifest in the next release", e.Name, e.Source, e.Want, e.Got)
}

// Verify reads the file from its source and checks its size and sha256 against the entry.
func Verify(ctx context.Context, src Source, e Entry) error {
	r, err := src.Open(ctx, e.Name)
	if err != nil {
		return fmt.Errorf("files: opening %s in %s: %w", e.Name, src.Describe(), err)
	}
	defer r.Close()
	v := NewVerifier(r, e, src.Describe())
	if _, err := io.Copy(io.Discard, v); err != nil {
		return err
	}
	return nil
}

// Verifier reads exactly an entry's bytes and fails at the last of them, before handing them on, when the size or
// the sha256 differs: a store that is given it never finishes an upload of the wrong content.
type Verifier struct {
	r      io.Reader
	e      Entry
	where  string
	h      hash.Hash
	n      int64
	failed error
}

// NewVerifier checks r against e; where names r's source in errors.
func NewVerifier(r io.Reader, e Entry, where string) *Verifier {
	return &Verifier{r: r, e: e, where: where, h: sha256.New()}
}

func (v *Verifier) Read(p []byte) (int, error) {
	if v.failed != nil {
		return 0, v.failed
	}
	if left := v.e.Size - v.n; int64(len(p)) > left+1 {
		p = p[:left+1]
	}
	n, err := v.r.Read(p)
	v.n += int64(n)
	if v.n > v.e.Size {
		v.failed = &MismatchError{Source: v.where, Name: v.e.Name, Want: fmt.Sprintf("%d bytes", v.e.Size), Got: "longer"}
		return 0, v.failed
	}
	v.h.Write(p[:n])
	if v.n == v.e.Size && n > 0 || v.n == v.e.Size && v.e.Size == 0 && errors.Is(err, io.EOF) {
		// The last bytes: check them before giving them out.
		if got := hex.EncodeToString(v.h.Sum(nil)); got != v.e.SHA256 {
			v.failed = &MismatchError{Source: v.where, Name: v.e.Name, Want: "sha256 " + v.e.SHA256, Got: "sha256 " + got}
			return 0, v.failed
		}
	}
	if errors.Is(err, io.EOF) && v.n < v.e.Size {
		v.failed = &MismatchError{Source: v.where, Name: v.e.Name, Want: fmt.Sprintf("%d bytes", v.e.Size), Got: fmt.Sprintf("%d bytes", v.n)}
		return n, v.failed
	}
	return n, err
}

// Mode is what a reset does with the stored files.
type Mode string

// The modes. Prune is the default.
const (
	// Wipe deletes every object under the prefix and loads the seed files again.
	Wipe Mode = "wipe"
	// Relink keeps what is stored and uploads only what is missing.
	Relink Mode = "relink"
	// Prune is Relink, and deletes the stored files no seed names.
	Prune Mode = "prune"
)

// ParseMode reads a mode's name.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case Wipe, Relink, Prune:
		return m, nil
	}
	return "", fmt.Errorf("files mode %q is none of wipe, relink, prune", s)
}

// Item is one object of a plan.
type Item struct {
	Key   string
	Entry Entry
	Size  int64
}

// Plan is what Apply will do in the store.
type Plan struct {
	Store  string
	Prefix string
	Mode   Mode
	// Keep is kept and named by a seed (relinked); Upload is missing; Replace is stored with other content than
	// its sha256 says; Delete goes.
	Keep, Upload, Replace, Delete []Item
	// Untouched counts the objects under the prefix that the mode leaves as they are, and their bytes.
	Untouched, UntouchedBytes int64
	// Fingerprint changes when an object under the prefix is added, removed or rewritten.
	Fingerprint string
}

// Bytes sums the sizes of the items.
func Bytes(items []Item) (n int64) {
	for _, it := range items {
		n += it.Size
	}
	return n
}

// Checked remembers which stored objects were read and found to match their key, by key and ETag, so a plan made
// again does not read them a second time.
type Checked struct {
	mu sync.Mutex
	ok map[string]bool
}

func (c *Checked) get(o Object) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, found := c.ok[o.Key+"\x00"+o.ETag]
	return v, found && o.ETag != ""
}

func (c *Checked) set(o Object, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok == nil {
		c.ok = map[string]bool{}
	}
	c.ok[o.Key+"\x00"+o.ETag] = ok
}

// BuildPlan lists the store under the prefix and works out what the mode does with the wanted files. It only
// reads; a stored object that a seed names is read in full and hashed, so damaged content is found.
func BuildPlan(ctx context.Context, store Store, prefix string, mode Mode, wanted []Entry, checked *Checked) (Plan, error) {
	if prefix != "" && (path.Clean(prefix)+"/" != prefix || !fs.ValidPath(path.Clean(prefix))) {
		return Plan{}, fmt.Errorf("files: prefix %q must be empty or a clean relative path ending in /", prefix)
	}
	if checked == nil {
		checked = &Checked{}
	}
	objects, err := store.List(ctx, prefix)
	if err != nil {
		return Plan{}, fmt.Errorf("files: listing %s under %q: %w", store.Describe(), prefix, err)
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	p := Plan{Store: store.Describe(), Prefix: prefix, Mode: mode}
	h := sha256.New()
	stored := map[string]Object{}
	for _, o := range objects {
		fmt.Fprintf(h, "%q %d %q %d\n", o.Key, o.Size, o.ETag, o.LastModified.UnixNano())
		if o.Key != MarkerKey {
			stored[o.Key] = o
		}
	}
	p.Fingerprint = hex.EncodeToString(h.Sum(nil))
	want := map[string]Entry{}
	for _, e := range wanted {
		if _, ok := want[Key(prefix, e.SHA256)]; !ok {
			want[Key(prefix, e.SHA256)] = e
		}
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e := want[k]
		o, ok := stored[k]
		switch {
		case mode == Wipe || !ok:
			p.Upload = append(p.Upload, Item{Key: k, Entry: e, Size: e.Size})
		default:
			good, err := matches(ctx, store, o, e, checked)
			if err != nil {
				return Plan{}, err
			}
			if good {
				p.Keep = append(p.Keep, Item{Key: k, Entry: e, Size: e.Size})
			} else {
				p.Replace = append(p.Replace, Item{Key: k, Entry: e, Size: o.Size})
			}
		}
	}
	for _, o := range objects {
		if o.Key == MarkerKey {
			continue
		}
		_, named := want[o.Key]
		switch {
		case mode == Wipe:
			p.Delete = append(p.Delete, Item{Key: o.Key, Size: o.Size})
		case named:
		case mode == Prune && shaPattern.MatchString(o.Key[len(prefix):]):
			p.Delete = append(p.Delete, Item{Key: o.Key, Size: o.Size})
		default:
			p.Untouched++
			p.UntouchedBytes += o.Size
		}
	}
	return p, nil
}

func matches(ctx context.Context, store Store, o Object, e Entry, checked *Checked) (bool, error) {
	if o.Size != e.Size {
		return false, nil
	}
	if ok, found := checked.get(o); found {
		return ok, nil
	}
	r, err := store.Open(ctx, o.Key)
	if err != nil {
		return false, fmt.Errorf("files: reading %s of %s to check its content: %w", o.Key, store.Describe(), err)
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return false, fmt.Errorf("files: reading %s of %s to check its content: %w", o.Key, store.Describe(), err)
	}
	ok := hex.EncodeToString(h.Sum(nil)) == e.SHA256
	checked.set(o, ok)
	return ok, nil
}

// Apply carries the plan out: with Wipe the deletes come first, otherwise the uploads do, so a failure never
// leaves a seed's file missing that was there. open gives a wanted file's content, which is checked again on its
// way into the store. done, when set, is told of each object.
func Apply(ctx context.Context, store Store, p Plan, open func(ctx context.Context, e Entry) (io.ReadCloser, string, error), done func(op, key string)) error {
	note := func(op, key string) {
		if done != nil {
			done(op, key)
		}
	}
	del := func() error {
		for _, it := range p.Delete {
			if it.Key == MarkerKey {
				return fmt.Errorf("files: the plan deletes the environment marker %s; refused", MarkerKey)
			}
			if err := store.Delete(ctx, it.Key); err != nil {
				return fmt.Errorf("files: deleting %s of %s: %w", it.Key, store.Describe(), err)
			}
			note("deleted", it.Key)
		}
		return nil
	}
	put := func(op string, items []Item) error {
		for _, it := range items {
			r, where, err := open(ctx, it.Entry)
			if err != nil {
				return fmt.Errorf("files: opening %s for %s: %w", it.Entry.Name, it.Key, err)
			}
			err = store.Put(ctx, it.Key, NewVerifier(r, it.Entry, where), it.Entry)
			_ = r.Close()
			if err != nil {
				return fmt.Errorf("files: storing %s as %s in %s: %w", it.Entry.Name, it.Key, store.Describe(), err)
			}
			note(op, it.Key)
		}
		return nil
	}
	if p.Mode == Wipe {
		if err := del(); err != nil {
			return err
		}
	}
	if err := put("uploaded", p.Upload); err != nil {
		return err
	}
	if err := put("replaced", p.Replace); err != nil {
		return err
	}
	if p.Mode != Wipe {
		return del()
	}
	return nil
}
