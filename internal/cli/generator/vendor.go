package generator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// VendorDep describes a vendored JavaScript dependency.
type VendorDep struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	Out     string `json:"out"`
	SHA256  string `json:"sha256,omitempty"`
}

// VendorLock is the structure of the hamr.vendor.json lock file.
type VendorLock struct {
	Deps map[string]VendorDep `json:"deps"`
}

// defaultRegistry contains built-in JS dependency definitions.
var defaultRegistry = map[string]VendorDep{
	"htmx": {
		Version: "2.0.11",
		URL:     "https://unpkg.com/htmx.org@{{.Version}}/dist/htmx.min.js",
		Out:     "frontend/static/js/htmx.min.js",
	},
	"idiomorph": {
		Version: "0.8.0",
		URL:     "https://unpkg.com/idiomorph@{{.Version}}/dist/idiomorph.min.js",
		Out:     "frontend/static/js/idiomorph.min.js",
	},
}

const lockFileName = "hamr.vendor.json"

// defaultStaticDir is where the scaffold keeps static assets.
const defaultStaticDir = "frontend/static"

// VendorAll downloads the selected registry dependencies into dir.
// When deps is nil or empty, all registry deps are vendored.
// If update is true, it re-downloads even if the lock file already has the dep.
func VendorAll(dir string, update bool, deps []string) error {
	return VendorAllIn(dir, "", update, deps)
}

// VendorAllIn is VendorAll with the static directory (hamr.toml [static].dir)
// that new deps are written under; "" keeps the scaffold default.
func VendorAllIn(dir, staticDir string, update bool, deps []string) error {
	lock, err := readLockFile(dir)
	if err != nil {
		return err
	}

	selected := deps
	if len(selected) == 0 {
		selected = make([]string, 0, len(defaultRegistry))
		for name := range defaultRegistry {
			selected = append(selected, name)
		}
	}

	for _, name := range selected {
		reg, ok := defaultRegistry[name]
		if !ok {
			return fmt.Errorf("unknown dependency %q (known: %s)", name, knownDeps())
		}
		reg.Out = inStaticDir(reg.Out, staticDir)
		if err := vendorDep(dir, name, reg.Version, reg, lock, update, false); err != nil {
			return fmt.Errorf("vendor %s: %w", name, err)
		}
	}

	return writeLockFile(dir, lock)
}

// VendorOne downloads a single dependency by name. The name may include a
// version suffix like "htmx@2.0.11".
func VendorOne(dir, nameArg string, update bool) error {
	return VendorOneIn(dir, "", nameArg, update)
}

// VendorOneIn is VendorOne with the static directory new deps are written
// under; a dep already in the lock file keeps its recorded path regardless.
func VendorOneIn(dir, staticDir, nameArg string, update bool) error {
	name, version := parseNameVersion(nameArg)

	reg, ok := defaultRegistry[name]
	if !ok {
		return fmt.Errorf("unknown dependency %q (known: %s)", name, knownDeps())
	}

	explicit := version != ""
	if explicit {
		reg.Version = version
	}
	reg.Out = inStaticDir(reg.Out, staticDir)

	lock, err := readLockFile(dir)
	if err != nil {
		return err
	}

	if err := vendorDep(dir, name, reg.Version, reg, lock, update, explicit); err != nil {
		return fmt.Errorf("vendor %s: %w", name, err)
	}

	return writeLockFile(dir, lock)
}

// inStaticDir moves a registry output path from the scaffold's default static
// directory to staticDir ("" = keep the default).
func inStaticDir(out, staticDir string) string {
	rest, ok := strings.CutPrefix(out, defaultStaticDir+"/")
	if staticDir == "" || !ok {
		return out
	}
	return filepath.ToSlash(filepath.Join(staticDir, rest))
}

// VendorVerify checks that all locked dependencies exist on disk and match
// their recorded SHA256 checksums.
func VendorVerify(dir string) error {
	lock, err := readLockFile(dir)
	if err != nil {
		return err
	}

	if len(lock.Deps) == 0 {
		return fmt.Errorf("no dependencies in %s", lockFileName)
	}

	var mismatches []string
	for name, dep := range lock.Deps {
		path := filepath.Join(dir, dep.Out)
		actual, err := checksumFile(path)
		if err != nil {
			mismatches = append(mismatches, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if actual != dep.SHA256 {
			mismatches = append(mismatches, fmt.Sprintf("%s: checksum mismatch (expected %s, got %s)", name, dep.SHA256, actual))
		}
	}

	if len(mismatches) > 0 {
		return fmt.Errorf("verification failed:\n  %s", strings.Join(mismatches, "\n  "))
	}

	return nil
}

// VendorCustom downloads a file from an arbitrary URL and saves it at the
// given output path relative to dir.
func VendorCustom(dir, url, out string) error {
	destPath := filepath.Join(dir, out)
	hash, err := downloadAndChecksum(url, destPath)
	if err != nil {
		return err
	}

	lock, err := readLockFile(dir)
	if err != nil {
		return err
	}

	// Use the output filename (without extension) as the dep name.
	name := strings.TrimSuffix(filepath.Base(out), filepath.Ext(out))
	lock.Deps[name] = VendorDep{
		URL:    url,
		Out:    out,
		SHA256: hash,
	}

	return writeLockFile(dir, lock)
}

// vendorDep handles the logic for a single dependency: skip if already valid,
// otherwise download and record in the lock file. explicit is true when the
// caller requested a specific version (a `name@version` pin); when false the
// passed version is just the registry default and must NOT override a locked
// pin (otherwise VendorAll — which `hamr new` runs — silently re-downloads
// pinned deps at the default and overwrites the lock).
func vendorDep(dir, name, version string, reg VendorDep, lock *VendorLock, update, explicit bool) error {
	existing, locked := lock.Deps[name]

	// A locked dep keeps its locked version unless we're updating or the caller
	// explicitly pinned a version.
	if locked && !update && !explicit {
		version = existing.Version
	}

	// If the lock already has this dep at this version, verify the file on disk
	// instead of re-downloading.
	if !update && locked && existing.Version == version {
		path := filepath.Join(dir, existing.Out)
		actual, err := checksumFile(path)
		if err == nil && actual == existing.SHA256 {
			return nil // already valid
		}
		// Fall through to re-download if file is missing or checksum differs.
	}

	url := resolveURL(reg.URL, version)

	// A dep already in the lock keeps its recorded output path. The registry
	// default moved (static/js → frontend/static/js) and projects on the old
	// layout reference the old path from their templates — re-vendoring must
	// not quietly write the update somewhere nothing is served from.
	out := reg.Out
	if locked && existing.Out != "" {
		out = existing.Out
	}
	destPath := filepath.Join(dir, out)

	hash, err := downloadAndChecksum(url, destPath)
	if err != nil {
		return err
	}

	lock.Deps[name] = VendorDep{
		Version: version,
		URL:     url,
		Out:     out,
		SHA256:  hash,
	}

	return nil
}

// readLockFile reads the lock file from dir. Returns an empty VendorLock if
// the file doesn't exist.
func readLockFile(dir string) (*VendorLock, error) {
	path := filepath.Join(dir, lockFileName)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &VendorLock{Deps: make(map[string]VendorDep)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read lock file: %w", err)
	}

	var lock VendorLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse lock file: %w", err)
	}
	if lock.Deps == nil {
		lock.Deps = make(map[string]VendorDep)
	}
	return &lock, nil
}

// writeLockFile writes the lock file to dir as indented JSON using an atomic
// temp-file + rename pattern.
func writeLockFile(dir string, lock *VendorLock) error {
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal lock file: %w", err)
	}
	data = append(data, '\n')

	path := filepath.Join(dir, lockFileName)
	tmp := path + ".tmp"

	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("create temp lock file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write temp lock file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync temp lock file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close temp lock file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename temp lock file: %w", err)
	}
	return nil
}

// downloadAndChecksum fetches url via HTTP GET, writes the body to destPath,
// and returns the SHA256 hex digest of the downloaded content.
func downloadAndChecksum(url, destPath string) (string, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return "", fmt.Errorf("create directory: %w", err)
	}

	f, err := os.Create(destPath)
	if err != nil {
		return "", fmt.Errorf("create file %s: %w", destPath, err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(f, io.TeeReader(resp.Body, h)); err != nil {
		return "", fmt.Errorf("write %s: %w", destPath, err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// checksumFile computes the SHA256 hex digest of a file.
func checksumFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resolveURL replaces the {{.Version}} placeholder in a URL template.
func resolveURL(urlTemplate, version string) string {
	return strings.ReplaceAll(urlTemplate, "{{.Version}}", version)
}

// parseNameVersion splits "name@version" into its parts.
// If there is no "@", version is empty.
func parseNameVersion(s string) (name, version string) {
	if before, after, ok := strings.CutLast(s, "@"); ok {
		return before, after
	}
	return s, ""
}

// knownDeps lists the registry names for error messages.
func knownDeps() string {
	names := make([]string, 0, len(defaultRegistry))
	for name := range defaultRegistry {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
