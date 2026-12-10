package cortext

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// openLocalEngine loads the native library named by the env overrides
// (CORTEXT_LIBRARY_PATH, or the release assets) and opens a fresh store.
func openLocalEngine(t *testing.T, name string) *Handle {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping native engine test in short mode")
	}
	ResetLibraryForTest()
	t.Cleanup(ResetLibraryForTest)
	if err := LoadLibrary(); err != nil {
		t.Fatalf("LoadLibrary: %v", err)
	}
	requireEngineV5(t)
	engine, err := New(filepath.Join(t.TempDir(), name), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(engine.Close)
	return engine
}

// requireEngineV5 skips when the loaded native predates the reference-time
// options layout (an older CORTEXT_LIBRARY_PATH build). With
// CORTEXT_REQUIRE_ENGINE_V5=1, as in CI, that is a failure instead.
func requireEngineV5(t *testing.T) {
	t.Helper()
	if initNativeProcessOptions().StructSize < unsafe.Sizeof(nativeProcessOptions{}) {
		skipUnlessV5Required(t, "native %s %s predates engine v5 reference time", LibraryPath(), Version())
	}
}

func skipUnlessV5Required(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("CORTEXT_REQUIRE_ENGINE_V5") == "1" {
		t.Fatalf("CORTEXT_REQUIRE_ENGINE_V5=1: "+format, args...)
	}
	t.Skipf(format, args...)
}

type packetContent struct {
	mimetype  string
	timestamp uint64
	payload   []byte
}

// packetMemories returns every memory of the given context arrays.
func packetMemories(t *testing.T, ctx map[string]any, keys ...string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, key := range keys {
		raw, ok := ctx[key]
		if !ok {
			t.Fatalf("context has no %s", key)
		}
		list, ok := raw.([]any)
		if !ok {
			t.Fatalf("context %s is %T, want array", key, raw)
		}
		for _, m := range list {
			out = append(out, m.(map[string]any))
		}
	}
	return out
}

func memoryContent(t *testing.T, memory map[string]any) []packetContent {
	t.Helper()
	var out []packetContent
	for _, c := range memory["content"].([]any) {
		entry := c.(map[string]any)
		payload, err := base64.StdEncoding.DecodeString(entry["base64"].(string))
		if err != nil {
			t.Fatalf("content base64: %v", err)
		}
		ts, ok := entry["timestamp"].(float64)
		if !ok {
			t.Fatalf("content entry has no numeric timestamp: %v", entry)
		}
		out = append(out, packetContent{
			mimetype:  entry["mimetype"].(string),
			timestamp: uint64(ts),
			payload:   payload,
		})
	}
	return out
}

// recalls reports whether any memory carries a payload containing needle.
func recalls(t *testing.T, memories []map[string]any, needle string) bool {
	t.Helper()
	for _, memory := range memories {
		for _, c := range memoryContent(t, memory) {
			if bytes.Contains(c.payload, []byte(needle)) {
				return true
			}
		}
	}
	return false
}

func TestNativeConfigLayoutMatchesCAPI(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("offsets below are the 64-bit C layout")
	}
	var native nativeConfig
	cases := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"struct_size", unsafe.Offsetof(native.StructSize), 0},
		{"focus", unsafe.Offsetof(native.Focus), 8},
		{"sensitivity", unsafe.Offsetof(native.Sensitivity), 16},
		{"stability", unsafe.Offsetof(native.Stability), 24},
		{"affect_interrupt", unsafe.Offsetof(native.AffectInterrupt), 32},
		{"signal_filter_audio_enabled", unsafe.Offsetof(native.SignalFilterAudioEnabled), 36},
		{"signal_filter_image_enabled", unsafe.Offsetof(native.SignalFilterImageEnabled), 40},
		{"signal_filter_text_enabled", unsafe.Offsetof(native.SignalFilterTextEnabled), 44},
		{"sizeof", unsafe.Sizeof(native), 48},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestNativeProcessOptionsLayoutMatchesCAPI(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("offsets below are the 64-bit C layout")
	}
	var native nativeProcessOptions
	cases := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"evidence_budget_bytes", unsafe.Offsetof(native.EvidenceBudgetBytes), 24},
		{"has_reference_ms", unsafe.Offsetof(native.HasReferenceMs), 32},
		{"as_of", unsafe.Offsetof(native.AsOf), 36},
		{"reference_ms", unsafe.Offsetof(native.ReferenceMs), 40},
		{"sizeof", unsafe.Sizeof(native), 48},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestProcessOptionsCarryTheReferenceTime(t *testing.T) {
	if testing.Short() && os.Getenv("CORTEXT_ASSETS_DIR") == "" && os.Getenv("CORTEXT_LIBRARY_PATH") == "" {
		t.Skip("skipping network asset download in short mode")
	}
	ResetLibraryForTest()
	t.Cleanup(ResetLibraryForTest)
	if err := LoadLibrary(); err != nil {
		t.Skipf("LoadLibrary: %v", err)
	}
	requireEngineV5(t)
	unset, err := makeNativeProcessOptions(&ProcessOptions{Retention: RetentionEphemeral})
	if err != nil {
		t.Fatalf("unset reference: %v", err)
	}
	if unset.HasReferenceMs != 0 || unset.AsOf != 0 || unset.ReferenceMs != 0 {
		t.Fatalf("unset reference = %+v", unset)
	}

	at := time.UnixMilli(1_783_463_360_158)
	native, err := makeNativeProcessOptions(&ProcessOptions{
		Retention: RetentionEphemeral, ReferenceTime: at, AsOf: true,
	})
	if err != nil {
		t.Fatalf("reference time: %v", err)
	}
	if native.HasReferenceMs != 1 || native.AsOf != 1 || native.ReferenceMs != 1_783_463_360_158 {
		t.Fatalf("native reference = %+v", native)
	}
	nearest, err := makeNativeProcessOptions(&ProcessOptions{Retention: RetentionEphemeral, ReferenceTime: at})
	if err != nil {
		t.Fatalf("reference time without as_of: %v", err)
	}
	if nearest.HasReferenceMs != 1 || nearest.AsOf != 0 {
		t.Fatalf("native reference without as_of = %+v", nearest)
	}

	if _, err := makeNativeProcessOptions(&ProcessOptions{AsOf: true}); err == nil {
		t.Fatal("AsOf without ReferenceTime was accepted")
	}
	if _, err := makeNativeProcessOptions(&ProcessOptions{ReferenceTime: time.UnixMilli(-1)}); err == nil {
		t.Fatal("a reference time before the Unix epoch was accepted")
	}
}

func TestProcessOptionsRejectFieldsTheNativeLacks(t *testing.T) {
	previous := fnProcessJSONOptionsInit
	t.Cleanup(func() { fnProcessJSONOptionsInit = previous })
	// An engine that predates the reference-time fields clips struct_size to
	// the evidence-budget layout.
	fnProcessJSONOptionsInit = func(o *nativeProcessOptions) {
		o.StructSize = unsafe.Offsetof(o.HasReferenceMs)
		o.IncludeEmbedding = 1
	}
	if _, err := makeNativeProcessOptions(&ProcessOptions{EvidenceBudgetBytes: 100}); err != nil {
		t.Fatalf("budget on a budget-aware engine: %v", err)
	}
	_, err := makeNativeProcessOptions(&ProcessOptions{ReferenceTime: time.UnixMilli(1)})
	if err == nil || !strings.Contains(err.Error(), "reference time") {
		t.Fatalf("reference time on an older engine: err = %v", err)
	}

	fnProcessJSONOptionsInit = func(o *nativeProcessOptions) {
		o.StructSize = unsafe.Offsetof(o.EvidenceBudgetBytes)
		o.IncludeEmbedding = 1
	}
	_, err = makeNativeProcessOptions(&ProcessOptions{EvidenceBudgetBytes: 100})
	if err == nil || !strings.Contains(err.Error(), "evidence budget") {
		t.Fatalf("budget on an older engine: err = %v", err)
	}
}

func TestProcessOptionsFallBackToTheLegacyRetentionLayout(t *testing.T) {
	previous := fnProcessJSONOptionsInit
	t.Cleanup(func() { fnProcessJSONOptionsInit = previous })
	// Released pre-v5 engines keep struct_size only when it equals their own
	// 24-byte layout and clip anything else to the include_embedding prefix.
	legacy := unsafe.Offsetof(nativeProcessOptions{}.EvidenceBudgetBytes)
	fnProcessJSONOptionsInit = func(o *nativeProcessOptions) {
		if o.StructSize != legacy {
			o.StructSize = unsafe.Offsetof(o.Retention)
		}
		o.IncludeEmbedding = 1
	}
	native, err := makeNativeProcessOptions(&ProcessOptions{Retention: RetentionEphemeral})
	if err != nil {
		t.Fatalf("retention on a pre-v5 engine: %v", err)
	}
	if native.StructSize != legacy || native.Retention != retentionEphemeralC {
		t.Fatalf("native options = %+v, want struct_size %d with Ephemeral retention", native, legacy)
	}
	if nativeIsEngineV5() {
		t.Fatal("a 24-byte options engine was reported as engine v5")
	}

	fnProcessJSONOptionsInit = func(o *nativeProcessOptions) {
		o.StructSize = unsafe.Offsetof(o.Retention)
		o.IncludeEmbedding = 1
	}
	if _, err := makeNativeProcessOptions(&ProcessOptions{Retention: RetentionDurable}); err == nil {
		t.Fatal("retention on an engine without the retention field was accepted")
	}
}

func TestConfigRejectsIncompatibleNativeABI(t *testing.T) {
	want := unsafe.Sizeof(nativeConfig{})
	if err := checkConfigForNative(want); err != nil {
		t.Fatalf("v3 struct size %d rejected: %v", want, err)
	}
	for _, bad := range []uintptr{0, 32, 64} {
		err := checkConfigForNative(bad)
		if err == nil || !strings.Contains(err.Error(), "incompatible native cortext_config ABI") {
			t.Errorf("checkConfigForNative(%d) = %v, want ABI mismatch error", bad, err)
		}
	}

	// Simulate an older v2 native whose cortext_config_init writes a 64-byte
	// struct when struct_size == 0. nativeConfigStructSize must absorb the
	// extra bytes in its probe buffer and report 64 cleanly.
	previous := fnConfigInit
	t.Cleanup(func() { fnConfigInit = previous })
	fnConfigInit = func(cfg *nativeConfig) {
		raw := unsafe.Slice((*byte)(unsafe.Pointer(cfg)), 64)
		for i := range raw {
			raw[i] = 0x5a
		}
		cfg.StructSize = 64
	}
	gotSize := nativeConfigStructSize()
	if gotSize != 64 {
		t.Fatalf("nativeConfigStructSize() = %d, want 64", gotSize)
	}
	if err := checkConfigForNative(gotSize); err == nil {
		t.Fatal("64-byte older native ABI was accepted")
	}
}

func TestReferenceTimeAsOfHidesLaterMemories(t *testing.T) {
	engine := openLocalEngine(t, "reference.db")
	durable := &ProcessOptions{Retention: RetentionDurable}
	if _, err := engine.ProcessTextWithOptions("The ferry to the island leaves from pier four.", "chat/ferry/old", durable); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	cutoff := time.Now()
	time.Sleep(50 * time.Millisecond)
	if _, err := engine.ProcessTextWithOptions("The ferry to the island now leaves from pier nine.", "chat/ferry/new", durable); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	if err := engine.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	query := "Which pier does the ferry to the island leave from?"
	ask := func(options *ProcessOptions) []map[string]any {
		ctx, err := engine.ProcessTextWithOptions(query, "query/public", options)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		return packetMemories(t, ctx, "retrieved_memory")
	}

	plain := ask(&ProcessOptions{Retention: RetentionEphemeral})
	if !recalls(t, plain, "pier four") || !recalls(t, plain, "pier nine") {
		t.Fatal("plain query did not recall both ferry memories")
	}
	nearest := ask(&ProcessOptions{Retention: RetentionEphemeral, ReferenceTime: cutoff})
	if !recalls(t, nearest, "pier four") || !recalls(t, nearest, "pier nine") {
		t.Fatal("reference time without AsOf dropped a memory; nothing should be dropped for being later")
	}
	asOf := ask(&ProcessOptions{Retention: RetentionEphemeral, ReferenceTime: cutoff, AsOf: true})
	if !recalls(t, asOf, "pier four") {
		t.Fatal("AsOf query lost the memory stored before the reference time")
	}
	if recalls(t, asOf, "pier nine") {
		t.Fatal("AsOf query returned a memory stored after the reference time")
	}
}

func TestContentEntriesCarryTheirTimestamps(t *testing.T) {
	engine := openLocalEngine(t, "timestamps.db")
	before := uint64(time.Now().UnixMilli())
	if _, err := engine.ProcessTextWithOptions("The garage door code is 8841.", "chat/garage",
		&ProcessOptions{Retention: RetentionDurable}); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	after := uint64(time.Now().UnixMilli())
	ctx, err := engine.ProcessTextWithOptions("What is the garage door code?", "query/public",
		&ProcessOptions{Retention: RetentionEphemeral})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	found := false
	for _, memory := range packetMemories(t, ctx, "retrieved_memory") {
		for _, c := range memoryContent(t, memory) {
			if !bytes.Contains(c.payload, []byte("8841")) {
				continue
			}
			found = true
			if c.timestamp < before || c.timestamp > after {
				t.Fatalf("content timestamp %d outside [%d, %d]", c.timestamp, before, after)
			}
		}
	}
	if !found {
		t.Fatal("garage memory not recalled")
	}
}

func TestProcessTextWithMediaStoresCallerPayload(t *testing.T) {
	engine := openLocalEngine(t, "text-media.db")
	photo := []byte{0xff, 0xd8, 0xff, 0xe0, 9, 8, 7, 0xff, 0xd9}
	durable := &ProcessOptions{Retention: RetentionDurable}

	if _, err := engine.ProcessTextWithMediaAndOptions("A photo of the parking ticket for level 4 spot 27.", "chat/parking",
		&Media{Data: photo, MimeType: "image/jpeg"}, durable); err != nil {
		t.Fatalf("ProcessTextWithMedia image payload: %v", err)
	}
	if _, err := engine.ProcessTextWithMediaAndOptions("The dentist appointment is on Thursday.", "chat/dentist",
		nil, durable); err != nil {
		t.Fatalf("ProcessTextWithMedia empty media: %v", err)
	}
	if _, err := engine.ProcessTextWithMediaAndOptions("Meeting notes.", "chat/notes",
		&Media{Data: []byte("# Standup\nShip the lighthouse release on Friday."), MimeType: "text/markdown"}, durable); err != nil {
		t.Fatalf("ProcessTextWithMedia text payload: %v", err)
	}

	byMime := map[string][]byte{}
	for _, query := range []string{"parking ticket level spot", "dentist appointment day", "lighthouse release"} {
		ctx, err := engine.ProcessTextWithMediaAndOptions(query, "query/public", nil,
			&ProcessOptions{Retention: RetentionEphemeral, EvidenceBudgetBytes: 4096})
		if err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		for _, memory := range packetMemories(t, ctx, "retrieved_memory") {
			for _, c := range memoryContent(t, memory) {
				if c.timestamp == 0 {
					t.Fatalf("stored content has unknown timestamp: %+v", c)
				}
				byMime[c.mimetype] = append(byMime[c.mimetype], c.payload...)
			}
		}
	}
	if !bytes.Contains(byMime["image/jpeg"], photo) {
		t.Fatalf("image/jpeg payload not stored in place of the text; got mimetypes %v", keys(byMime))
	}
	if !bytes.Contains(byMime["text/plain"], []byte("dentist appointment is on Thursday")) {
		t.Fatal("empty media did not store the canonical text")
	}
	if !bytes.Contains(byMime["text/markdown"], []byte("lighthouse release")) {
		t.Fatal("text/markdown payload not recalled as text")
	}
}

func TestStandingMemoryHoldsDirectivesApart(t *testing.T) {
	engine := openLocalEngine(t, "standing.db")
	durable := &ProcessOptions{Retention: RetentionDurable}
	if _, err := engine.ProcessTextWithOptions(
		"From now on, always respond in concise bullet points and include exact version numbers when I ask about software libraries.",
		"chat/rules", durable); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	if _, err := engine.ProcessTextWithOptions("The ferry to the island leaves at 9 from pier four.", "chat/ferry", durable); err != nil {
		t.Fatalf("ProcessText: %v", err)
	}
	ctx, err := engine.ProcessTextWithOptions("When does the ferry leave?", "query/public",
		&ProcessOptions{Retention: RetentionEphemeral})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	standing := packetMemories(t, ctx, "standing_memory")
	if !recalls(t, standing, "always respond in concise bullet points") {
		t.Fatalf("standing directive missing from standing_memory (got %d standing, %d retrieved, %d working)",
			len(standing), len(packetMemories(t, ctx, "retrieved_memory")), len(packetMemories(t, ctx, "working_memory")))
	}
	// standing_memory holds only directives; the fact stays in the ranking.
	if recalls(t, standing, "leaves at 9 from pier four") {
		t.Fatal("non-directive fact placed in standing_memory")
	}
	if !recalls(t, packetMemories(t, ctx, "retrieved_memory"), "leaves at 9 from pier four") {
		t.Fatal("ferry fact missing from retrieved_memory")
	}
}

func TestMaterializeModelPlacesMmprojBesideGemma2(t *testing.T) {
	modelsRoot := localModelsRoot(t)
	manifest, err := loadModelManifest(modelsRoot)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	mmproj, err := findModelAsset(manifest, mmprojAssetName)
	if err != nil {
		t.Fatalf("manifest missing %s: %v", mmprojAssetName, err)
	}
	cache := t.TempDir()
	paths, err := materializeModelLocked(cache, modelsRoot)
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	beside := filepath.Join(filepath.Dir(paths.modelPath), "mmproj-embeddinggemma-2-Q8_0.gguf")
	if paths.mmprojPath != beside {
		t.Fatalf("mmproj path = %s, want %s", paths.mmprojPath, beside)
	}
	if ok, got := fileMatchesSpec(beside, mmproj.Size, mmproj.SHA256); !ok {
		t.Fatalf("mmproj beside Gemma2 at %s: sha256 %q, want %s (size %d)", beside, got, mmproj.SHA256, mmproj.Size)
	}
}

func TestModelEnvRejectsMissingPaths(t *testing.T) {
	tmpDir := t.TempDir()
	dummyFile := filepath.Join(tmpDir, "dummy.gguf")
	if err := os.WriteFile(dummyFile, []byte("ok"), 0o644); err != nil {
		t.Fatalf("write dummy file: %v", err)
	}

	t.Run("missing model path", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", filepath.Join(tmpDir, "missing.gguf"))
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", "")
		t.Setenv("CORTEXT_MODEL_DIR", "")
		if _, err := ensureModelEnv(); err == nil || !strings.Contains(err.Error(), "CORTEXT_GEMMA2_MODEL_PATH") {
			t.Fatalf("ensureModelEnv error = %v, want CORTEXT_GEMMA2_MODEL_PATH error", err)
		}
	})

	t.Run("directory as model path", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", tmpDir)
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", "")
		t.Setenv("CORTEXT_MODEL_DIR", "")
		if _, err := ensureModelEnv(); err == nil || !strings.Contains(err.Error(), "CORTEXT_GEMMA2_MODEL_PATH") {
			t.Fatalf("ensureModelEnv error = %v, want CORTEXT_GEMMA2_MODEL_PATH error", err)
		}
	})

	t.Run("missing mmproj path", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", dummyFile)
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", filepath.Join(tmpDir, "missing-mmproj.gguf"))
		t.Setenv("CORTEXT_MODEL_DIR", "")
		if _, err := ensureModelEnv(); err == nil || !strings.Contains(err.Error(), "CORTEXT_GEMMA2_MMPROJ_PATH") {
			t.Fatalf("ensureModelEnv error = %v, want CORTEXT_GEMMA2_MMPROJ_PATH error", err)
		}
	})

	t.Run("missing model dir", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", "")
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", "")
		t.Setenv("CORTEXT_MODEL_DIR", filepath.Join(tmpDir, "missing-dir"))
		if _, err := ensureModelEnv(); err == nil || !strings.Contains(err.Error(), "CORTEXT_MODEL_DIR") {
			t.Fatalf("ensureModelEnv error = %v, want CORTEXT_MODEL_DIR error", err)
		}
	})

	t.Run("file as model dir", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", "")
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", "")
		t.Setenv("CORTEXT_MODEL_DIR", dummyFile)
		if _, err := ensureModelEnv(); err == nil || !strings.Contains(err.Error(), "CORTEXT_MODEL_DIR") {
			t.Fatalf("ensureModelEnv error = %v, want CORTEXT_MODEL_DIR error", err)
		}
	})
}

func TestNewHonorsGemma2EnvOverrides(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping native engine test in short mode")
	}
	model := os.Getenv("CORTEXT_GEMMA2_MODEL_PATH")
	mmproj := os.Getenv("CORTEXT_GEMMA2_MMPROJ_PATH")
	if model == "" {
		var err error
		model, err = MaterializeModel(":memory:")
		if err != nil {
			t.Fatalf("MaterializeModel: %v", err)
		}
	}
	if mmproj == "" {
		mmproj = filepath.Join(filepath.Dir(model), "mmproj-embeddinggemma-2-Q8_0.gguf")
	}

	t.Run("explicit model and mmproj paths", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", model)
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", mmproj)
		t.Setenv("CORTEXT_MODEL_DIR", "")
		engine := openLocalEngine(t, "gemma2-explicit.db")
		if _, err := engine.ProcessText("Bailey likes tennis balls.", "chat/main"); err != nil {
			t.Fatalf("ProcessText with explicit paths: %v", err)
		}
	})

	t.Run("model dir override", func(t *testing.T) {
		t.Setenv("CORTEXT_GEMMA2_MODEL_PATH", "")
		t.Setenv("CORTEXT_GEMMA2_MMPROJ_PATH", "")
		t.Setenv("CORTEXT_MODEL_DIR", filepath.Dir(model))
		engine := openLocalEngine(t, "gemma2-dir.db")
		if _, err := engine.ProcessText("Bailey likes tennis balls.", "chat/main"); err != nil {
			t.Fatalf("ProcessText with CORTEXT_MODEL_DIR=%s: %v", filepath.Dir(model), err)
		}
	})
}

// localModelsRoot resolves a models tree (manifest.json plus assembled files
// or chunks) from CORTEXT_ASSETS_DIR, either the models tree itself or a
// release tree containing models/, else from the downloaded release assets.
func localModelsRoot(t *testing.T) string {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("CORTEXT_ASSETS_DIR"))
	if dir == "" {
		if testing.Short() {
			t.Skip("skipping release asset download in short mode")
		}
		root, err := EnsureAssets()
		if err != nil {
			t.Fatalf("EnsureAssets: %v", err)
		}
		return modelsRootFromAssets(root)
	}
	for _, root := range []string{filepath.Join(dir, "models"), dir} {
		if st, err := os.Stat(filepath.Join(root, "manifest.json")); err == nil && !st.IsDir() {
			return root
		}
	}
	t.Skipf("no models manifest under %s", dir)
	return ""
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
