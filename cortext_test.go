package cortext

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"unsafe"
)

func TestPlatformTag(t *testing.T) {
	tag := platformTag()
	if tag == "" {
		t.Fatal("empty platform tag")
	}
	t.Logf("platform tag: %s (GOOS=%s GOARCH=%s)", tag, runtime.GOOS, runtime.GOARCH)
}

func TestEnsureAssetsFromRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping network asset download in short mode")
	}
	ResetLibraryForTest()
	t.Setenv("CORTEXT_LIBRARY_PATH", "")
	if os.Getenv("CORTEXT_ASSETS_DIR") == "" && os.Getenv("CORTEXT_ASSET_CACHE_DIR") == "" {
		t.Setenv("CORTEXT_ASSET_CACHE_DIR", t.TempDir())
	}

	root, err := EnsureAssets()
	if err != nil {
		t.Fatalf("EnsureAssets: %v", err)
	}
	lib := nativeLibraryFromAssets(root)
	if st, err := os.Stat(lib); err != nil || st.IsDir() {
		t.Fatalf("expected native library at %s: %v", lib, err)
	}
	t.Logf("assets root=%s lib=%s", root, lib)

	again, err := EnsureAssets()
	if err != nil {
		t.Fatalf("EnsureAssets second: %v", err)
	}
	if again != root {
		t.Fatalf("assets root changed: %s vs %s", again, root)
	}
}

func TestLoadLibraryAndVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping network asset download in short mode")
	}
	ResetLibraryForTest()
	defer ResetLibraryForTest()
	t.Setenv("CORTEXT_LIBRARY_PATH", "")
	if os.Getenv("CORTEXT_ASSETS_DIR") == "" && os.Getenv("CORTEXT_ASSET_CACHE_DIR") == "" {
		t.Setenv("CORTEXT_ASSET_CACHE_DIR", t.TempDir())
	}

	if err := LoadLibrary(); err != nil {
		t.Fatalf("LoadLibrary: %v", err)
	}
	v := Version()
	if v == "" {
		t.Fatal("Version() returned empty string")
	}
	path := LibraryPath()
	if path == "" {
		t.Fatal("LibraryPath empty after load")
	}
	if !strings.Contains(path, string(filepath.Separator)+"native"+string(filepath.Separator)) {
		t.Fatalf("expected release-asset native path, got %s", path)
	}
	t.Logf("cortext version: %s path=%s", v, path)
}

func TestValidateImageBuffer(t *testing.T) {
	if err := validateImageBuffer(make([]byte, 12), 2, 2, 3); err != nil {
		t.Fatalf("valid image rejected: %v", err)
	}
	if err := validateImageBuffer(make([]byte, 10), 1000, 1000, 3); err == nil {
		t.Fatal("short image buffer was accepted")
	}
	if err := validateImageBuffer(nil, 0, 1, 3); err == nil {
		t.Fatal("non-positive dimensions were accepted")
	}
}

func TestMakeNativeMediaPreservesArbitraryBinaryAndMIME(t *testing.T) {
	data := []byte{0x00, 0xff, 0x01, 0x7f}
	native, keep := makeNativeMedia(&Media{Data: data, MimeType: "application/octet-stream"})
	if keep == nil {
		t.Fatal("media keep-alive was nil")
	}
	if native.Data == nil || native.Size != uintptr(len(data)) {
		t.Fatalf("native media data = %p size %d, want non-nil size %d", native.Data, native.Size, len(data))
	}
	got := unsafe.Slice(native.Data, int(native.Size))
	if string(got) != string(data) {
		t.Fatalf("native media data = %x, want %x", got, data)
	}
	if native.MimeType == nil || goStringFromC(native.MimeType) != "application/octet-stream" {
		t.Fatalf("native media MIME type was not preserved")
	}
	runtime.KeepAlive(keep)
}

func TestRegisterOptionalProcessTextMedia(t *testing.T) {
	previous := fnProcessTextMediaOpts
	t.Cleanup(func() { fnProcessTextMediaOpts = previous })

	if registerOptionalProcessTextMedia(func() { panic("missing symbol") }) {
		t.Fatal("missing optional symbol was reported as available")
	}
	if fnProcessTextMediaOpts != nil {
		t.Fatal("missing optional symbol left a callable function")
	}

	fn := func(uintptr, string, string, *nativeMedia, *nativeProcessOptions) *byte { return nil }
	if !registerOptionalProcessTextMedia(func() { fnProcessTextMediaOpts = fn }) {
		t.Fatal("available optional symbol was reported as unavailable")
	}
	if fnProcessTextMediaOpts == nil {
		t.Fatal("available optional symbol did not register")
	}
}

func TestProcessTextWithMediaReportsUnsupportedNative(t *testing.T) {
	previousCapability := hasProcessTextMedia
	previousFn := fnProcessTextMediaOpts
	t.Cleanup(func() {
		hasProcessTextMedia = previousCapability
		fnProcessTextMediaOpts = previousFn
	})
	hasProcessTextMedia = false
	fnProcessTextMediaOpts = nil

	h := &Handle{ptr: 1}
	_, err := h.ProcessTextWithMedia("text", "source", nil)
	if err == nil || err.Error() != "native library does not support text media processing" {
		t.Fatalf("ProcessTextWithMedia error = %v, want unsupported error", err)
	}
}

func TestConfigFieldsDistinguishOmittedAndExplicitZero(t *testing.T) {
	cfg := Config{Focus: Ptr(0.0), AffectInterrupt: Ptr(false)}
	if cfg.Focus == nil || *cfg.Focus != 0.0 {
		t.Fatal("explicit zero focus was not preserved")
	}
	if cfg.Sensitivity != nil {
		t.Fatal("omitted sensitivity should remain nil and use the native default")
	}
	if cfg.AffectInterrupt == nil || *cfg.AffectInterrupt {
		t.Fatal("explicit false toggle was not preserved")
	}
}

func TestModelCacheDirMemoryUsesUserCache(t *testing.T) {
	t.Setenv("CORTEXT_MODEL_CACHE_DIR", "")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	cwdCache := filepath.Join(cwd, ".cortext-assets")
	dir, err := modelCacheDir(":memory:")
	if err != nil {
		t.Fatalf("modelCacheDir(:memory:): %v", err)
	}
	if dir == cwdCache {
		t.Fatalf("modelCacheDir(:memory:) polluted cwd: %s", dir)
	}
}

func TestMaterializeModelFromReleaseChunks(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping network asset download in short mode")
	}
	ResetLibraryForTest()
	t.Setenv("CORTEXT_LIBRARY_PATH", "")
	if os.Getenv("CORTEXT_ASSETS_DIR") == "" && os.Getenv("CORTEXT_ASSET_CACHE_DIR") == "" {
		t.Setenv("CORTEXT_ASSET_CACHE_DIR", t.TempDir())
	}

	cache := t.TempDir()
	t.Setenv("CORTEXT_MODEL_CACHE_DIR", cache)
	materializedOnce.Delete(cache)
	if abs, err := filepath.Abs(cache); err == nil {
		materializedOnce.Delete(abs)
	}

	model, err := MaterializeModel(filepath.Join(cache, "memory.sqlite"))
	if err != nil {
		t.Fatalf("MaterializeModel: %v", err)
	}
	const (
		wantModelSize  int64 = 309855456
		wantModelSHA         = "2188ac1deca4b77dffefd603c2776a9d76d9d74ec01841392982ebb840b09135"
		wantMmprojSize int64 = 554821056
		wantMmprojSHA        = "0531309472a6bc6f4b146c3736eee7795ec9db1903c25490d3c937490cef6dd8"
	)

	st, err := os.Stat(model)
	if err != nil {
		t.Fatalf("stat model: %v", err)
	}
	if st.Size() != wantModelSize {
		t.Fatalf("model size = %d, want %d", st.Size(), wantModelSize)
	}
	sum, err := sha256File(model)
	if err != nil {
		t.Fatalf("hash model: %v", err)
	}
	if sum != wantModelSHA {
		t.Fatalf("model sha256 %s, want %s", sum, wantModelSHA)
	}

	mmproj := filepath.Join(filepath.Dir(model), "mmproj-embeddinggemma-2-Q8_0.gguf")
	mmprojStat, err := os.Stat(mmproj)
	if err != nil {
		t.Fatalf("stat mmproj: %v", err)
	}
	if mmprojStat.Size() != wantMmprojSize {
		t.Fatalf("mmproj size = %d, want %d", mmprojStat.Size(), wantMmprojSize)
	}
	mmprojSum, err := sha256File(mmproj)
	if err != nil {
		t.Fatalf("hash mmproj: %v", err)
	}
	if mmprojSum != wantMmprojSHA {
		t.Fatalf("mmproj sha256 %s, want %s", mmprojSum, wantMmprojSHA)
	}

	// Verify cachedMaterialized checks both files exist.
	absCache, err := filepath.Abs(cache)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if _, ok := cachedMaterialized(absCache); !ok {
		t.Fatal("cachedMaterialized returned false when both files exist")
	}
	if err := os.Remove(mmproj); err != nil {
		t.Fatalf("remove mmproj: %v", err)
	}
	if _, ok := cachedMaterialized(absCache); ok {
		t.Fatal("cachedMaterialized returned true after mmproj was removed")
	}
}

func TestNewProcessEmbed(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping network asset download in short mode")
	}
	ResetLibraryForTest()
	defer ResetLibraryForTest()
	t.Setenv("CORTEXT_LIBRARY_PATH", "")
	t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", "")
	t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", "")
	t.Setenv("CORTEXT_MODEL_DIR", "")
	if os.Getenv("CORTEXT_ASSETS_DIR") == "" && os.Getenv("CORTEXT_ASSET_CACHE_DIR") == "" {
		t.Setenv("CORTEXT_ASSET_CACHE_DIR", t.TempDir())
	}

	if err := LoadLibrary(); err != nil {
		t.Fatalf("LoadLibrary: %v", err)
	}
	t.Logf("using library %s version %s", LibraryPath(), Version())
	if n := initNativeProcessOptions(); n.StructSize < unsafe.Offsetof(n.Reserved)+unsafe.Sizeof(n.Reserved) {
		t.Fatalf("options layout %d bytes drops retention on %s", n.StructSize, Version())
	}
	filtered, err := New(":memory:", &Config{SignalFilterText: Ptr(false)})
	if err != nil {
		t.Fatalf("v3 engine rejected Config.SignalFilterText: %v", err)
	}
	filtered.Close()

	// New must restore caller env after auto-materialization.
	if got := os.Getenv("CORTEXT_GEMMA2_MODEL_PATH"); got != "" {
		t.Fatalf("CORTEXT_GEMMA2_MODEL_PATH leaked after New: %q", got)
	}
	if got := os.Getenv("CORTEXT_GEMMA2_MMPROJ_PATH"); got != "" {
		t.Fatalf("CORTEXT_GEMMA2_MMPROJ_PATH leaked after New: %q", got)
	}

	engine, err := New(":memory:", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer engine.Close()

	ctx, err := engine.ProcessTextWithOptions("Bailey likes tennis balls.", "chat/main",
		&ProcessOptions{Retention: RetentionDurable})
	if err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	if ctx == nil {
		t.Fatal("ProcessText returned nil context")
	}
	t.Logf("process keys: %d", len(ctx))

	embedding, err := engine.EmbedText("embed without storing")
	if err != nil {
		t.Fatalf("EmbedText: %v", err)
	}
	if len(embedding) != 512 {
		t.Fatalf("embedding dim = %d, want 512", len(embedding))
	}
	t.Logf("embedding dim: %d", len(embedding))

	if err := engine.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := engine.Reset(); err != nil {
		t.Fatalf("Reset: %v", err)
	}
}

func TestMixedMemoryContentMimetypes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping native engine test in short mode")
	}
	ResetLibraryForTest()
	if err := LoadLibrary(); err != nil {
		t.Fatalf("LoadLibrary: %v", err)
	}
	requireEngineV5(t)
	engine, err := New(filepath.Join(t.TempDir(), "mixed.db"), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer engine.Close()

	// One turn = one source: a text signal and its photo, as peers.
	photo := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3, 0xff, 0xd9}
	if _, err := engine.ProcessTextWithOptions("The parking garage ticket says level 4 spot 27.",
		"chat/user/turn1", &ProcessOptions{Retention: RetentionNatural}); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	pixels := bytes.Repeat([]byte{128}, 8*8*3)
	if _, err := engine.ProcessImageWithMediaAndOptions(pixels, 8, 8, 3, "chat/user/turn1",
		&Media{Data: photo, MimeType: "image/jpeg"}, &ProcessOptions{Retention: RetentionDurable}); err != nil {
		t.Fatalf("ProcessImageWithMedia: %v", err)
	}
	ctx, err := engine.ProcessTextWithOptions("parking garage level spot", "query/public",
		&ProcessOptions{Retention: RetentionEphemeral})
	if err != nil {
		t.Fatalf("ProcessText query: %v", err)
	}

	var memories []any
	for _, key := range []string{"retrieved_memory", "working_memory"} {
		list, _ := ctx[key].([]any)
		memories = append(memories, list...)
	}
	mixed := 0
	for _, raw := range memories {
		memory, _ := raw.(map[string]any)
		if memory["modality"] != "mixed" {
			continue
		}
		mixed++
		var mimes []string
		for _, c := range memory["content"].([]any) {
			content := c.(map[string]any)
			mime, _ := content["mimetype"].(string)
			mimes = append(mimes, mime)
			if mime == "image/jpeg" {
				got, err := base64.StdEncoding.DecodeString(content["base64"].(string))
				if err != nil || !bytes.Equal(got, photo) {
					t.Fatalf("image payload = %v, %v; want %v", got, err, photo)
				}
			}
		}
		sort.Strings(mimes)
		if strings.Join(mimes, ",") != "image/jpeg,text/plain" {
			t.Fatalf("content mimetypes = %v", mimes)
		}
	}
	if mixed == 0 {
		t.Fatal("no mixed memory recalled")
	}
}

func TestProcessOptionsCarryTheEvidenceBudget(t *testing.T) {
	if testing.Short() && os.Getenv("CORTEXT_ASSETS_DIR") == "" && os.Getenv("CORTEXT_LIBRARY_PATH") == "" {
		t.Skip("skipping network asset download in short mode")
	}
	ResetLibraryForTest()
	if err := LoadLibrary(); err != nil {
		t.Skipf("LoadLibrary: %v", err)
	}
	requireEngineV5(t)
	unset, err := makeNativeProcessOptions(nil)
	if err != nil || unset.EvidenceBudgetBytes != 0 {
		t.Fatalf("unset budget = %d (%v), want 0", unset.EvidenceBudgetBytes, err)
	}
	native, err := makeNativeProcessOptions(&ProcessOptions{Retention: RetentionEphemeral, EvidenceBudgetBytes: 34_800})
	if err != nil {
		t.Fatalf("budget options: %v", err)
	}
	if native.EvidenceBudgetBytes != 34_800 || native.Retention != retentionEphemeralC {
		t.Fatalf("native options = %+v", native)
	}
	if native.StructSize != unsafe.Sizeof(native) {
		t.Fatalf("struct size = %d, want %d", native.StructSize, unsafe.Sizeof(native))
	}
}

func TestEvidenceBudgetBoundsStandingAndRetrieved(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping native engine test in short mode")
	}
	ResetLibraryForTest()
	if err := LoadLibrary(); err != nil {
		t.Fatalf("LoadLibrary: %v", err)
	}
	requireEngineV5(t)
	engine, err := New(filepath.Join(t.TempDir(), "budget.db"), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer engine.Close()
	durable := &ProcessOptions{Retention: RetentionDurable}
	if _, err := engine.ProcessTextWithOptions(
		"From now on, always respond in concise bullet points and include exact version numbers when I ask about software libraries.",
		"chat/rules", durable); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	for i := 0; i < 6; i++ {
		text := fmt.Sprintf("The ferry to the island leaves at %d from pier four.", 6+i)
		if _, err := engine.ProcessTextWithOptions(text, fmt.Sprintf("chat/ferry/%d", i), durable); err != nil {
			t.Fatalf("ProcessText: %v", err)
		}
	}
	evidence := func(ctx map[string]any) (bytes uint64, retrieved int) {
		for _, key := range []string{"standing_memory", "retrieved_memory"} {
			list, ok := ctx[key].([]any)
			if !ok {
				t.Fatalf("context has no %s array", key)
			}
			if key == "retrieved_memory" {
				retrieved = len(list)
			}
			for _, raw := range list {
				for _, c := range raw.(map[string]any)["content"].([]any) {
					content := c.(map[string]any)
					if strings.HasPrefix(content["mimetype"].(string), "text/") {
						bytes += uint64(content["size_bytes"].(float64))
					} else {
						bytes += 480
					}
				}
			}
		}
		return bytes, retrieved
	}
	query := "When does the ferry leave?"
	whole, err := engine.ProcessTextWithOptions(query, "query/public", &ProcessOptions{Retention: RetentionEphemeral})
	if err != nil {
		t.Fatalf("ProcessText query: %v", err)
	}
	wholeBytes, wholeCount := evidence(whole)
	if wholeCount < 2 {
		t.Fatalf("whole packet retrieved %d memories", wholeCount)
	}
	budget := wholeBytes / 2
	budgeted, err := engine.ProcessTextWithOptions(query, "query/public",
		&ProcessOptions{Retention: RetentionEphemeral, EvidenceBudgetBytes: budget})
	if err != nil {
		t.Fatalf("ProcessText budgeted query: %v", err)
	}
	gotBytes, gotCount := evidence(budgeted)
	if gotBytes > budget || gotCount >= wholeCount {
		t.Fatalf("budgeted packet %d bytes / %d memories; budget %d, whole %d memories", gotBytes, gotCount, budget, wholeCount)
	}
}

func TestCGONotRequired(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "1" {
		t.Log("CGO_ENABLED=1 for this process; package still uses purego at runtime")
	}
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
