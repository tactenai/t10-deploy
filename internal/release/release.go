// Package release reads pin sets: every image a deployment runs, by an
// immutable reference.
package release

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"t10-deploy/internal/fetch"
)

// Manifests names a manifests bundle by address and sha256.
type Manifests struct {
	URL    string `yaml:"url"`
	SHA256 string `yaml:"sha256"`
}

// Release is one pin set.
type Release struct {
	Name   string            `yaml:"release"`
	Images map[string]string `yaml:"images"`
	// Manifests, when set, is a tar.gz of the public components' deploy/k8s/
	// folders at the pinned commits (the folder layout a checkout has), so a
	// cluster renders with no clones.
	Manifests *Manifests `yaml:"manifests"`
	// Source says where the file came from: embedded, cache or fetched. Digest is its sha256.
	Source string `yaml:"-"`
	Digest string `yaml:"-"`
}

var (
	digestRe = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	shaTagRe = regexp.MustCompile(`:sha-[0-9a-f]{7,40}$`)
)

// Load reads releases/<name>.yaml and checks every pin.
func Load(dir fs.FS, name string) (*Release, error) {
	data, err := fs.ReadFile(dir, name+".yaml")
	if err != nil {
		return nil, fmt.Errorf("release %s: no such release (have %s)", name, strings.Join(List(dir), ", "))
	}
	return Parse(data, name)
}

// Parse reads one release file and checks it.
func Parse(data []byte, name string) (*Release, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var r Release
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("release %s: %w", name, err)
	}
	if r.Name != name {
		return nil, fmt.Errorf("release %s: the file says release %q", name, r.Name)
	}
	if m := r.Manifests; m != nil && (!strings.HasPrefix(m.URL, "https://") || len(m.SHA256) != 64) {
		return &r, fmt.Errorf("release %s: manifests needs an https url and a sha256", name)
	}
	return &r, r.Check()
}

// Check refuses any image not pinned by a sha- tag or a digest.
func (r *Release) Check() error {
	var bad []string
	for name, ref := range r.Images {
		if !Immutable(ref) {
			bad = append(bad, fmt.Sprintf("%s (%s)", name, ref))
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		return fmt.Errorf("release %s: pin these by a sha- tag or a digest: %s", r.Name, strings.Join(bad, ", "))
	}
	return nil
}

// Immutable says whether an image reference can't move.
func Immutable(ref string) bool { return digestRe.MatchString(ref) || shaTagRe.MatchString(ref) }

// Image returns the pinned reference for an image name.
func (r *Release) Image(name string) (string, bool) {
	ref, ok := r.Images[name]
	return ref, ok
}

// List names the releases there are, newest last.
func List(dir fs.FS) []string {
	entries, _ := fs.ReadDir(dir, ".")
	var out []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return Less(out[i], out[j]) })
	return out
}

// Less orders release tags by their numbers, so v2026.12.11 comes before
// v2026.12.11.1 and v2026.12.11.3 before v2026.12.11.10; a plain string sort gets both wrong.
func Less(a, b string) bool {
	x, y := tagNumbers(a), tagNumbers(b)
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	if len(x) != len(y) {
		return len(x) < len(y)
	}
	return a < b
}

func tagNumbers(tag string) []int {
	var n []int
	for _, part := range strings.Split(strings.TrimPrefix(tag, "v"), ".") {
		v, err := strconv.Atoi(part)
		if err != nil {
			v = -1
		}
		n = append(n, v)
	}
	return n
}

// DefaultURL is where data releases are published, one GitHub release per tag.
const DefaultURL = "https://github.com/tactenai/t10-deploy/releases/download"

// Resolve finds a release: embedded in the tool, else in the cache, else
// fetched from baseURL/<name>/<name>.yaml and checked against the .sha256 beside
// it. wantDigest, when set, is the digest the file must have, whichever way it
// was found.
func Resolve(embedded fs.FS, cache *fetch.Cache, baseURL, name, wantDigest string) (*Release, error) {
	done := func(data []byte, source string) (*Release, error) {
		sum := fetch.Sum(data)
		if wantDigest != "" && sum != wantDigest {
			return nil, fmt.Errorf("release %s (%s): sha256 is %s, release_digest says %s", name, source, sum, wantDigest)
		}
		r, err := Parse(data, name)
		if r != nil {
			r.Source, r.Digest = source, sum
		}
		return r, err
	}
	if embedded != nil {
		if data, err := fs.ReadFile(embedded, name+".yaml"); err == nil {
			return done(data, "embedded")
		}
	}
	if cache != nil {
		d := wantDigest
		if d == "" {
			d = cache.Named("releases", name)
		}
		if d != "" {
			if data, ok := cache.Cached(d); ok {
				return done(data, "cache")
			}
		}
	}
	if cache == nil {
		return nil, notFound(embedded, name, nil)
	}
	base := strings.TrimSuffix(baseURL, "/") + "/" + name
	digest := wantDigest
	if digest == "" {
		text, err := cache.Download(base + "/" + name + ".yaml.sha256")
		if err != nil {
			return nil, notFound(embedded, name, err)
		}
		if digest, err = fetch.DigestFile(text); err != nil {
			return nil, fmt.Errorf("release %s: %s.yaml.sha256: %w", name, name, err)
		}
	}
	data, _, err := cache.Get(base+"/"+name+".yaml", digest)
	if err != nil {
		if errors.Is(err, fetch.ErrOffline) {
			return nil, notFound(embedded, name, err)
		}
		return nil, fmt.Errorf("release %s: %w", name, err)
	}
	r, err := done(data, "fetched")
	if err == nil {
		err = cache.Name("releases", name, r.Digest)
	}
	return r, err
}

func notFound(embedded fs.FS, name string, cause error) error {
	have := "none"
	if embedded != nil {
		if l := List(embedded); len(l) > 0 {
			have = strings.Join(l, ", ")
		}
	}
	if cause != nil && errors.Is(cause, fetch.ErrOffline) {
		return fmt.Errorf("release %s: not built into this tool (it has %s), not cached, and the network can't be reached: connect once to fetch it, or use a release this tool has", name, have)
	}
	if cause != nil {
		return fmt.Errorf("release %s: not built into this tool (it has %s) and couldn't be fetched: %w", name, have, cause)
	}
	return fmt.Errorf("release %s: no such release (have %s)", name, have)
}
