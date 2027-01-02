package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"v1.0.0", "1.0.0", 0},
		{"1.0.0", "1.0.1", -1},
		{"1.2.0", "1.10.0", -1},
		{"2.0.0", "1.9.9", 1},
		{"1.0.0-alpha.1", "1.0.0", -1},
		{"1.0.0", "1.0.0-beta.1", 1},
		{"1.0.0-alpha.1", "1.0.0-beta.1", -1},
	}
	for _, tc := range cases {
		got := CompareVersions(tc.a, tc.b)
		if got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestBuildCandidateURLs(t *testing.T) {
	raw := "https://github.com/plumebot/plumeDesk/releases/latest/download/update-manifest.json"

	cands, err := BuildCandidateURLs(raw, true, "https://custom.example.com")
	if err != nil {
		t.Fatalf("BuildCandidateURLs failed: %v", err)
	}
	if len(cands) != len(DefaultCNMirrors)+2 {
		t.Fatalf("got %d candidates, want %d", len(cands), len(DefaultCNMirrors)+2)
	}
	if cands[0].Mirror != "https://custom.example.com/" || cands[0].URL != "https://custom.example.com/"+raw {
		t.Fatalf("unexpected first candidate: %+v", cands[0])
	}
	if cands[len(cands)-1].Mirror != "direct" || cands[len(cands)-1].URL != raw {
		t.Fatalf("unexpected last candidate: %+v", cands[len(cands)-1])
	}

	directOnly, err := BuildCandidateURLs(raw, false, "")
	if err != nil {
		t.Fatalf("BuildCandidateURLs(no-cn) failed: %v", err)
	}
	if len(directOnly) != 1 || directOnly[0].Mirror != "direct" {
		t.Fatalf("expected only direct candidate, got %+v", directOnly)
	}

	if _, err := BuildCandidateURLs(raw, true, "http://insecure.example.com/"); err == nil {
		t.Fatalf("expected non-HTTPS custom mirror to be rejected")
	}
}

func makeMockServerZip(t *testing.T, binName string, payload []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(binName)
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func TestRunSelfUpdateWithMirrorFallbackAndAtomicReplace(t *testing.T) {
	oldMirrors := DefaultCNMirrors
	defer func() { DefaultCNMirrors = oldMirrors }()

	newBinary := []byte{0x7f, 'E', 'L', 'F', 'N', 'E', 'W', 'B', 'I', 'N'}
	zipData, zipSHA := makeMockServerZip(t, "plume-server", newBinary)

	var manifest UpdateManifest
	manifest.Version = "1.2.3"
	manifest.Channel = "stable"
	manifest.Assets.LinuxAMD64 = &UpdateAsset{
		URL:      "plumedesk-server-linux-amd64-1.2.3.zip",
		SHA256:   zipSHA,
		Size:     int64(len(zipData)),
		Filename: "plumedesk-server-linux-amd64-1.2.3.zip",
	}
	manifestBytes, _ := json.Marshal(manifest)

	badMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer badMirror.Close()

	goodMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "update-manifest.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(manifestBytes)
			return
		}
		if strings.Contains(r.URL.Path, "plumedesk-server-linux-amd64-1.2.3.zip") {
			_, _ = w.Write(zipData)
			return
		}
		http.NotFound(w, r)
	}))
	defer goodMirror.Close()

	// Route via a single test client that accepts both TLS test server certs.
	DefaultCNMirrors = []string{badMirror.URL + "/", goodMirror.URL + "/"}
	client := goodMirror.Client()
	// Make sure client also trusts badMirror by using an InsecureSkipVerify-capable transport on test-only client.
	tr := goodMirror.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.InsecureSkipVerify = true
	client.Transport = tr

	dir := t.TempDir()
	realBin := filepath.Join(dir, "plume-server")
	if err := os.WriteFile(realBin, []byte("OLDBIN"), 0755); err != nil {
		t.Fatalf("write old bin: %v", err)
	}
	target := realBin
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(dir, "plumedesk")
		if err := os.Symlink(realBin, linkPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		target = linkPath
	}

	var logBuf bytes.Buffer
	res, err := RunSelfUpdate(UpdateOptions{
		Channel:             "stable",
		CNAccel:             true,
		CurrentVersion:      "1.0.0",
		TargetPath:          target,
		NoRestart:           true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		HTTPClient:          client,
		Out:                 &logBuf,
		ManifestBaseURL:     "https://github.invalid/releases/latest/download/update-manifest.json",
		AssetBaseURL:        "https://github.invalid/releases/download/v1.2.3",
		allowPrivateForTest: true,
	})
	if err != nil {
		t.Fatalf("RunSelfUpdate failed: %v\nlog:\n%s", err, logBuf.String())
	}
	if !res.HasUpdate || !res.Updated || res.LatestVersion != "1.2.3" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.UsedMirror != goodMirror.URL+"/" {
		t.Fatalf("expected fallback to goodMirror %s, got %s", goodMirror.URL+"/", res.UsedMirror)
	}

	gotBytes, err := os.ReadFile(realBin)
	if err != nil {
		t.Fatalf("read updated bin: %v", err)
	}
	if !bytes.Equal(gotBytes, newBinary) {
		t.Fatalf("updated binary mismatch: got %q, want %q", gotBytes, newBinary)
	}

	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(target)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink %s to be preserved, err=%v", target, err)
		}
	}
}

func TestRunSelfUpdateRejectsBadSHA256(t *testing.T) {
	oldMirrors := DefaultCNMirrors
	defer func() { DefaultCNMirrors = oldMirrors }()

	zipData, _ := makeMockServerZip(t, "plume-server", []byte{0x7f, 'E', 'L', 'F', 'B', 'A', 'D'})
	var manifest UpdateManifest
	manifest.Version = "2.0.0"
	manifest.Channel = "stable"
	manifest.Assets.LinuxAMD64 = &UpdateAsset{
		URL:      "plumedesk-server-linux-amd64-2.0.0.zip",
		SHA256:   strings.Repeat("0", 64),
		Size:     int64(len(zipData)),
		Filename: "plumedesk-server-linux-amd64-2.0.0.zip",
	}
	manifestBytes, _ := json.Marshal(manifest)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "update-manifest.json") {
			_, _ = w.Write(manifestBytes)
			return
		}
		_, _ = w.Write(zipData)
	}))
	defer srv.Close()

	DefaultCNMirrors = []string{srv.URL + "/"}
	dir := t.TempDir()
	realBin := filepath.Join(dir, "plume-server")
	if err := os.WriteFile(realBin, []byte("ORIG"), 0755); err != nil {
		t.Fatalf("write orig: %v", err)
	}

	var logBuf bytes.Buffer
	_, err := RunSelfUpdate(UpdateOptions{
		Channel:             "stable",
		CNAccel:             true,
		CurrentVersion:      "1.0.0",
		TargetPath:          realBin,
		NoRestart:           true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		HTTPClient:          srv.Client(),
		Out:                 &logBuf,
		ManifestBaseURL:     srv.URL + "/update-manifest.json",
		AssetBaseURL:        srv.URL,
		allowPrivateForTest: true,
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 failure, got: %v", err)
	}
	got, _ := os.ReadFile(realBin)
	if string(got) != "ORIG" {
		t.Fatalf("original binary was modified on bad SHA: %q", got)
	}
}

func TestRunSelfUpdateCheckOnlyAndUpToDate(t *testing.T) {
	oldMirrors := DefaultCNMirrors
	defer func() { DefaultCNMirrors = oldMirrors }()

	zipData, zipSHA := makeMockServerZip(t, "plume-server", []byte{0x7f, 'E', 'L', 'F', 'O', 'K'})
	var manifest UpdateManifest
	manifest.Version = "1.5.0"
	manifest.Channel = "stable"
	manifest.Assets.LinuxAMD64 = &UpdateAsset{
		URL:      "plumedesk-server-linux-amd64-1.5.0.zip",
		SHA256:   zipSHA,
		Size:     int64(len(zipData)),
		Filename: "plumedesk-server-linux-amd64-1.5.0.zip",
	}
	manifestBytes, _ := json.Marshal(manifest)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "update-manifest.json") {
			_, _ = w.Write(manifestBytes)
			return
		}
		_, _ = w.Write(zipData)
	}))
	defer srv.Close()

	DefaultCNMirrors = []string{srv.URL + "/"}
	dir := t.TempDir()
	realBin := filepath.Join(dir, "plume-server")
	if err := os.WriteFile(realBin, []byte("KEEP"), 0755); err != nil {
		t.Fatalf("write keep: %v", err)
	}

	var logBuf bytes.Buffer
	res, err := RunSelfUpdate(UpdateOptions{
		Channel:             "stable",
		CNAccel:             true,
		CurrentVersion:      "1.0.0",
		TargetPath:          realBin,
		CheckOnly:           true,
		NoRestart:           true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		HTTPClient:          srv.Client(),
		Out:                 &logBuf,
		ManifestBaseURL:     srv.URL + "/update-manifest.json",
		AssetBaseURL:        srv.URL,
		allowPrivateForTest: true,
	})
	if err != nil {
		t.Fatalf("check-only failed: %v", err)
	}
	if !res.HasUpdate || res.Updated {
		t.Fatalf("expected HasUpdate=true Updated=false, got %+v", res)
	}
	got, _ := os.ReadFile(realBin)
	if string(got) != "KEEP" {
		t.Fatalf("check-only modified target file: %q", got)
	}

	// Up-to-date should skip download/replace
	res2, err := RunSelfUpdate(UpdateOptions{
		Channel:             "stable",
		CNAccel:             true,
		CurrentVersion:      "1.5.0",
		TargetPath:          realBin,
		NoRestart:           true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		HTTPClient:          srv.Client(),
		Out:                 &logBuf,
		ManifestBaseURL:     srv.URL + "/update-manifest.json",
		AssetBaseURL:        srv.URL,
		allowPrivateForTest: true,
	})
	if err != nil {
		t.Fatalf("up-to-date failed: %v", err)
	}
	if res2.HasUpdate || res2.Updated {
		t.Fatalf("expected up-to-date skip, got %+v", res2)
	}

	// Force should replace even when versions match
	res3, err := RunSelfUpdate(UpdateOptions{
		Channel:             "stable",
		CNAccel:             true,
		CurrentVersion:      "1.5.0",
		TargetPath:          realBin,
		Force:               true,
		NoRestart:           true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		HTTPClient:          srv.Client(),
		Out:                 &logBuf,
		ManifestBaseURL:     srv.URL + "/update-manifest.json",
		AssetBaseURL:        srv.URL,
		allowPrivateForTest: true,
	})
	if err != nil {
		t.Fatalf("force update failed: %v", err)
	}
	if !res3.Updated {
		t.Fatalf("expected force update to replace binary, got %+v", res3)
	}
	got3, _ := os.ReadFile(realBin)
	if !bytes.Equal(got3, []byte{0x7f, 'E', 'L', 'F', 'O', 'K'}) {
		t.Fatalf("expected updated content after force, got %q", got3)
	}
}

func TestUpdaterBlocksSSRFAndUntrustedAssetHost(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"9.9.9"}`))
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	_, err := RunSelfUpdate(UpdateOptions{
		Channel:         "stable",
		CNAccel:         false,
		CurrentVersion:  "1.0.0",
		TargetPath:      filepath.Join(t.TempDir(), "plume-server"),
		CheckOnly:       true,
		NoRestart:       true,
		GOOS:            "linux",
		GOARCH:          "amd64",
		HTTPClient:      srv.Client(),
		Out:             &logBuf,
		ManifestBaseURL: srv.URL + "/update-manifest.json",
		// allowPrivateForTest deliberately false (production default)
	})
	if err == nil || !strings.Contains(err.Error(), "拒绝访问") {
		t.Fatalf("expected SSRF block error for loopback server, got: %v", err)
	}

	if _, err := buildAssetRawURL(UpdateOptions{}, "1.2.3", &UpdateAsset{
		URL: "https://evil.example.com/plume-server.zip",
	}); err == nil {
		t.Fatalf("expected untrusted asset host to be rejected")
	}
	if got, err := buildAssetRawURL(UpdateOptions{}, "1.2.3", &UpdateAsset{
		URL: "https://objects.githubusercontent.com/some/path.zip",
	}); err != nil || !strings.HasPrefix(got, "https://objects.githubusercontent.com/") {
		t.Fatalf("expected whitelisted asset host allowed, got=%q err=%v", got, err)
	}
	if _, err := BuildCandidateURLs("https://github.com/plumebot/plumeDesk/releases/latest/download/update-manifest.json", true, "https://user:pass@mirror.example.com/"); err == nil {
		t.Fatalf("expected custom mirror with embedded credentials to be rejected")
	}
}
