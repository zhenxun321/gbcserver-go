package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPlatformTargetMapping(t *testing.T) {
	cases := []struct {
		goos, goarch, goarm string
		want                string
	}{
		{"windows", "amd64", "", "windows-amd64"},
		{"linux", "arm64", "", "linux-arm64-aarch64"},
		{"linux", "arm", "5", "linux-armv5"},
		{"linux", "arm", "6", "linux-armv6"},
		{"linux", "arm", "7", "linux-armv7"},
		{"darwin", "arm64", "", "darwin-arm64"},
	}
	for _, tc := range cases {
		if got := PlatformTarget(tc.goos, tc.goarch, tc.goarm); got != tc.want {
			t.Errorf("PlatformTarget(%q,%q,%q)=%q, want %q", tc.goos, tc.goarch, tc.goarm, got, tc.want)
		}
	}
}

func TestDownloadAndApplyUpdateWithSHA256Verification(t *testing.T) {
	binName := ExpectedBinaryName(runtime.GOOS)
	newBinContent := []byte("NEW_GBCSERVER_BINARY_V115")

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create(binName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(newBinContent); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()
	sumBytes := sha256.Sum256(zipBytes)
	validHash := hex.EncodeToString(sumBytes[:])

	target := CurrentPlatformTarget()
	assetName := ExpectedAssetName(target)

	var servedHash = validHash
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS.txt":
			fmt.Fprintf(w, "%s  %s\n", servedHash, assetName)
		case "/" + assetName:
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	workDir := t.TempDir()
	fakeExe := filepath.Join(workDir, binName)
	if err := os.WriteFile(fakeExe, []byte("OLD_GBCSERVER_BINARY"), 0o755); err != nil {
		t.Fatal(err)
	}

	match := MatchReleaseAssets([]ReleaseAsset{
		{Name: assetName, BrowserDownloadURL: srv.URL + "/" + assetName, Size: int64(len(zipBytes))},
		{Name: ChecksumAssetName, BrowserDownloadURL: srv.URL + "/SHA256SUMS.txt", Size: 128},
	}, target)

	// 1. 校验和不匹配时必须拒绝替换并保留旧文件
	servedHash = strings.Repeat("0", 64)
	if _, err := DownloadAndApplyUpdate(context.Background(), srv.Client(), match, filepath.Join(workDir, "staging"), fakeExe, "test-agent"); err == nil {
		t.Fatalf("expected sha256 mismatch error")
	}
	stillOld, _ := os.ReadFile(fakeExe)
	if string(stillOld) != "OLD_GBCSERVER_BINARY" {
		t.Fatalf("binary should remain unchanged on checksum mismatch")
	}

	// 2. 校验和匹配时应成功替换并保留 .old 备份
	servedHash = validHash
	res, err := DownloadAndApplyUpdate(context.Background(), srv.Client(), match, filepath.Join(workDir, "staging"), fakeExe, "test-agent")
	if err != nil {
		t.Fatalf("DownloadAndApplyUpdate failed: %v", err)
	}
	if res.SHA256 != validHash {
		t.Fatalf("unexpected hash: %s", res.SHA256)
	}
	replaced, err := os.ReadFile(fakeExe)
	if err != nil || !bytes.Equal(replaced, newBinContent) {
		t.Fatalf("expected replaced binary content, got %q err=%v", string(replaced), err)
	}
	oldBackup, err := os.ReadFile(fakeExe + ".old")
	if err != nil || string(oldBackup) != "OLD_GBCSERVER_BINARY" {
		t.Fatalf("expected .old backup binary, got %q err=%v", string(oldBackup), err)
	}
}

func TestNormalizeExecutablePathStripsDeletedSuffix(t *testing.T) {
	if got := normalizeExecutablePath("/usr/local/lib/gbcserver/gbcserver (deleted)"); got != "/usr/local/lib/gbcserver/gbcserver" {
		t.Fatalf("expected stripped path, got %q", got)
	}
	if got := normalizeExecutablePath("   "); got != "" {
		t.Fatalf("expected empty path, got %q", got)
	}
}

func TestRewriteMirrorDownloadURL(t *testing.T) {
	assetURL := "https://github.com/zhenxun321/gbcserver-go/releases/download/v1.1.9/gbcserver-linux-amd64.zip"
	cases := []struct {
		name    string
		rawURL  string
		apiBase string
		want    string
	}{
		{
			name:    "prefix proxy rewrites github download URL",
			rawURL:  assetURL,
			apiBase: "https://mirror.example.com/https://api.github.com",
			want:    "https://mirror.example.com/" + assetURL,
		},
		{
			name:    "prefix proxy without trailing slash",
			rawURL:  assetURL,
			apiBase: "https://mirror.example.com/proxy/https://api.github.com",
			want:    "https://mirror.example.com/proxy/" + assetURL,
		},
		{
			name:    "already prefixed is not doubled",
			rawURL:  "https://mirror.example.com/" + assetURL,
			apiBase: "https://mirror.example.com/https://api.github.com",
			want:    "https://mirror.example.com/" + assetURL,
		},
		{
			name:    "default api base unchanged",
			rawURL:  assetURL,
			apiBase: "https://api.github.com",
			want:    assetURL,
		},
		{
			name:    "dedicated api reverse proxy unchanged",
			rawURL:  assetURL,
			apiBase: "https://gh-api.example.com",
			want:    assetURL,
		},
	}
	for _, tc := range cases {
		if got := RewriteMirrorDownloadURL(tc.rawURL, tc.apiBase); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCanReplaceExecutable(t *testing.T) {
	dir := t.TempDir()
	fakeExe := filepath.Join(dir, ExpectedBinaryName(runtime.GOOS))
	if err := os.WriteFile(fakeExe, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !CanReplaceExecutable(fakeExe) {
		t.Fatalf("expected temp executable dir to be writable")
	}
	if CanReplaceExecutable(filepath.Join(dir, "nonexistent-subdir", "gbcserver")) {
		t.Fatalf("expected non-existent directory to return false")
	}
}

func TestDownloadAndApplyUpdateWithProgressAndStagingCleanup(t *testing.T) {
	binName := ExpectedBinaryName(runtime.GOOS)
	newBinContent := bytes.Repeat([]byte("GBCSERVER_V125_"), 2048)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create(binName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(newBinContent); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()
	sumBytes := sha256.Sum256(zipBytes)
	validHash := hex.EncodeToString(sumBytes[:])

	target := CurrentPlatformTarget()
	assetName := ExpectedAssetName(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS.txt":
			fmt.Fprintf(w, "%s  %s\n", validHash, assetName)
		case "/" + assetName:
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	workDir := t.TempDir()
	fakeExe := filepath.Join(workDir, binName)
	if err := os.WriteFile(fakeExe, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	stagingDir := filepath.Join(workDir, ".update-staging")
	staleDir := filepath.Join(stagingDir, ".gbcserver-update-stale")
	if err := os.MkdirAll(staleDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "leftover.tmp"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	match := MatchReleaseAssets([]ReleaseAsset{
		{Name: assetName, BrowserDownloadURL: srv.URL + "/" + assetName, Size: int64(len(zipBytes))},
		{Name: ChecksumAssetName, BrowserDownloadURL: srv.URL + "/SHA256SUMS.txt", Size: 128},
	}, target)

	var events []UpdateProgress
	_, err = DownloadAndApplyUpdateWithProgress(context.Background(), srv.Client(), match, stagingDir, fakeExe, "test-agent", func(p UpdateProgress) {
		events = append(events, p)
	})
	if err != nil {
		t.Fatalf("DownloadAndApplyUpdateWithProgress failed: %v", err)
	}
	seen := map[string]bool{}
	var maxDownloaded int64
	for _, ev := range events {
		seen[ev.Stage] = true
		if ev.DownloadedBytes > maxDownloaded {
			maxDownloaded = ev.DownloadedBytes
		}
	}
	for _, stage := range []string{"checksum", "downloading", "verifying", "extracting", "replacing"} {
		if !seen[stage] {
			t.Fatalf("expected progress stage %q to be reported, events=%+v", stage, events)
		}
	}
	if maxDownloaded != int64(len(zipBytes)) {
		t.Fatalf("expected maxDownloaded=%d, got %d", len(zipBytes), maxDownloaded)
	}
	if _, statErr := os.Stat(stagingDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty stagingDir to be removed after update, err=%v", statErr)
	}
	if !cleanupFileWithRetry(fakeExe+".old", nil) {
		t.Fatalf("expected cleanupFileWithRetry to remove .old binary")
	}
	if _, statErr := os.Stat(fakeExe + ".old"); !os.IsNotExist(statErr) {
		t.Fatalf("expected .old binary to be removed, err=%v", statErr)
	}
}

func TestMatchReleaseAssetsParsesPluginArchiveAndRawMirrorRewrite(t *testing.T) {
	assets := []ReleaseAsset{
		{Name: "GBCPlugin-v1.1.1.zip", BrowserDownloadURL: "https://github.com/zhenxun321/gbcserver-go/releases/download/v1.2.6/GBCPlugin-v1.1.1.zip", Size: 100},
		{Name: "GBCPlugin-v1.1.2.zip", BrowserDownloadURL: "https://github.com/zhenxun321/gbcserver-go/releases/download/v1.2.6/GBCPlugin-v1.1.2.zip", Size: 200},
	}
	match := MatchReleaseAssets(assets, CurrentPlatformTarget())
	if match.PluginVersion != "1.1.2" || match.PluginAssetName != "GBCPlugin-v1.1.2.zip" || match.PluginAssetSize != 200 {
		t.Fatalf("unexpected plugin archive match: %+v", match)
	}

	rawURL := "https://raw.githubusercontent.com/PrismarineJS/minecraft-data/master/data/dataPaths.json"
	want := "https://mirror.example.com/" + rawURL
	if got := RewriteMirrorDownloadURL(rawURL, "https://mirror.example.com/https://api.github.com"); got != want {
		t.Fatalf("expected raw mirror rewrite %q, got %q", want, got)
	}
}
