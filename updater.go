package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	BinDir  string `yaml:"bin_dir"`
	TmpDir  string `yaml:"tmp_dir"`
	GHToken string `yaml:"gh_token"`
	Tools   []Tool `yaml:"tools"`
}

type Tool struct {
	Name           string            `yaml:"name"`
	Repo           string            `yaml:"repo"`
	Binary         string            `yaml:"binary,omitempty"`
	Version        string            `yaml:"version,omitempty"`
	VersionCommand string            `yaml:"version_command"`
	VersionRegex   string            `yaml:"version_regex,omitempty"`
	Asset          string            `yaml:"asset,omitempty"`
	Assets         map[string]string `yaml:"assets,omitempty"`
	DownloadURL    string            `yaml:"download_url,omitempty"`
	ArchivePath    string            `yaml:"archive_path,omitempty"`
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

var defaultVersionRegex = regexp.MustCompile(`(\d+\.\d+\.\d+(?:[-+][\w.]+)?)`)

func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if c.GHToken != "" && os.Getenv("GITHUB_TOKEN") == "" {
		os.Setenv("GITHUB_TOKEN", c.GHToken)
	}
	return &c, nil
}

func updateTool(binDir, tmpDir string, t Tool, dryRun bool) error {
	if t.Name == "" || t.Repo == "" {
		return errors.New("name and repo are required")
	}
	binary := t.Binary
	if binary == "" {
		binary = t.Name
	}
	dest := filepath.Join(binDir, binary)

	pinned := strings.TrimSpace(t.Version)
	if pinned == "latest" {
		pinned = ""
	}

	rel, err := fetchRelease(t.Repo, pinned)
	if err != nil {
		return fmt.Errorf("fetch release: %w", err)
	}
	tag := rel.TagName
	targetVer := strings.TrimPrefix(tag, "v")

	current := currentVersion(t, dest)
	cmp := compareVersions(current, targetVer)
	isPinned := pinned != ""

	switch {
	case current == "":
		fmt.Printf("[%s] not installed, installing %s\n", t.Name, targetVer)
	case isPinned && versionEqual(current, targetVer):
		fmt.Printf("[%s] pinned at %s; up-to-date\n", t.Name, targetVer)
		return nil
	case isPinned:
		fmt.Printf("[%s] pinned at %s; current=%s; updating\n", t.Name, targetVer, current)
	case cmp >= 0:
		fmt.Printf("[%s] up-to-date (current=%s, latest=%s)\n", t.Name, current, targetVer)
		return nil
	default:
		fmt.Printf("[%s] update available: %s -> %s\n", t.Name, current, targetVer)
	}

	if dryRun {
		return nil
	}

	var downloadURL, downloadName string
	if t.DownloadURL != "" {
		downloadURL = renderAsset(t.DownloadURL, tag, targetVer)
		downloadName = filepath.Base(downloadURL)
	} else {
		assetName, err := resolveAsset(t, tag, targetVer)
		if err != nil {
			return err
		}
		for i := range rel.Assets {
			if rel.Assets[i].Name == assetName {
				downloadURL = rel.Assets[i].BrowserDownloadURL
				downloadName = rel.Assets[i].Name
				break
			}
		}
		if downloadURL == "" {
			return fmt.Errorf("asset %q not found in release %s", assetName, rel.TagName)
		}
	}

	fmt.Printf("[%s] downloading %s\n", t.Name, downloadName)
	tmp, err := os.MkdirTemp(tmpDir, "binup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	archivePath := filepath.Join(tmp, downloadName)
	if err := download(downloadURL, archivePath); err != nil {
		return fmt.Errorf("download: %w", err)
	}

	innerName := renderAsset(t.ArchivePath, tag, targetVer)
	if innerName == "" {
		innerName = binary
	}
	extracted, err := extractBinary(archivePath, innerName, tmp)
	if err != nil {
		return fmt.Errorf("extract: %w", err)
	}

	if err := installBinary(extracted, dest); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	fmt.Printf("[%s] installed %s -> %s\n", t.Name, targetVer, dest)
	return nil
}

func resolveAsset(t Tool, tag, version string) (string, error) {
	if t.Asset != "" {
		return renderAsset(t.Asset, tag, version), nil
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	name, ok := t.Assets[platform]
	if !ok {
		return "", fmt.Errorf("no asset template or assets[%s] entry configured", platform)
	}
	return renderAsset(name, tag, version), nil
}

func renderAsset(s, tag, version string) string {
	s = strings.ReplaceAll(s, "{tag}", tag)
	s = strings.ReplaceAll(s, "{os}", runtime.GOOS)
	s = strings.ReplaceAll(s, "{arch}", runtime.GOARCH)
	s = strings.ReplaceAll(s, "{version}", version)
	return s
}

func currentVersion(t Tool, dest string) string {
	cmdStr := t.VersionCommand
	if cmdStr == "" {
		return ""
	}
	cmdStr = strings.ReplaceAll(cmdStr, "{bin}", dest)
	// If the command starts with just the binary name (no path), rewrite it to
	// the absolute managed path so we always check the right binary, not
	// whatever happens to be first on $PATH.
	if first, rest, hasSep := strings.Cut(cmdStr, " "); !strings.ContainsRune(first, '/') && first == filepath.Base(dest) {
		if hasSep {
			cmdStr = dest + " " + rest
		} else {
			cmdStr = dest
		}
	}
	cmd := exec.Command("sh", "-c", cmdStr)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	re := defaultVersionRegex
	if t.VersionRegex != "" {
		r, err := regexp.Compile(t.VersionRegex)
		if err == nil {
			re = r
		}
	}
	m := re.FindStringSubmatch(string(out))
	if len(m) >= 2 {
		return m[1]
	}
	if len(m) == 1 {
		return m[0]
	}
	return ""
}

func normalizeRepo(repo string) string {
	repo = strings.TrimSpace(repo)
	repo = strings.TrimPrefix(repo, "https://")
	repo = strings.TrimPrefix(repo, "http://")
	repo = strings.TrimPrefix(repo, "github.com/")
	repo = strings.TrimSuffix(repo, "/")
	repo = strings.TrimSuffix(repo, ".git")
	return repo
}

func fetchRelease(repo, version string) (*ghRelease, error) {
	repo = normalizeRepo(repo)
	if version == "" {
		return getRelease(fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo))
	}
	tag := version
	if !strings.HasPrefix(tag, "v") {
		tag = "v" + tag
	}
	rel, err := getRelease(fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", repo, tag))
	if err == nil {
		return rel, nil
	}
	if tag != version {
		if rel2, err2 := getRelease(fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", repo, version)); err2 == nil {
			return rel2, nil
		}
	}
	return nil, err
}

func getRelease(url string) (*ghRelease, error) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == 403 {
			return nil, fmt.Errorf("github api rate limit exceeded — set GITHUB_TOKEN to raise the limit")
		}
		return nil, fmt.Errorf("github api %d: %s", resp.StatusCode, string(body))
	}
	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

func download(url, dest string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

func extractBinary(archive, innerName, workDir string) (string, error) {
	switch {
	case strings.HasSuffix(archive, ".tar.gz"), strings.HasSuffix(archive, ".tgz"):
		return extractTarGz(archive, innerName, workDir)
	case strings.HasSuffix(archive, ".zip"):
		return extractZip(archive, innerName, workDir)
	default:
		return archive, nil
	}
}

func extractTarGz(archive, innerName, workDir string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) != innerName && hdr.Name != innerName {
			continue
		}
		out := filepath.Join(workDir, "bin")
		w, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(w, tr); err != nil {
			w.Close()
			return "", err
		}
		w.Close()
		return out, nil
	}
	return "", fmt.Errorf("binary %q not found in archive", innerName)
}

func extractZip(archive, innerName, workDir string) (string, error) {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return "", err
	}
	defer r.Close()
	for _, zf := range r.File {
		if filepath.Base(zf.Name) != innerName && zf.Name != innerName {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return "", err
		}
		out := filepath.Join(workDir, "bin")
		w, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			rc.Close()
			return "", err
		}
		if _, err := io.Copy(w, rc); err != nil {
			rc.Close()
			w.Close()
			return "", err
		}
		rc.Close()
		w.Close()
		return out, nil
	}
	return "", fmt.Errorf("binary %q not found in zip", innerName)
}

func installBinary(src, dest string) error {
	tmp := dest + ".tmp"
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

func versionEqual(a, b string) bool {
	return strings.EqualFold(strings.TrimPrefix(a, "v"), strings.TrimPrefix(b, "v"))
}

func compareVersions(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	pa := splitVersion(a)
	pb := splitVersion(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func splitVersion(v string) []int {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out
		}
		out = append(out, n)
	}
	return out
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
