// Package cortext is a pure-Go (no CGO) binding for the Cortext multimodal
// memory engine. Shared libraries and model shards come from the
// augmem/cortext.cpp GitHub Release asset tarball (see EnsureAssets), or from
// CORTEXT_LIBRARY_PATH / CORTEXT_ASSETS_DIR when set explicitly.
package cortext

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

// Config overrides native defaults. Nil fields retain their native defaults.
type Config struct {
	Focus             *float64
	Sensitivity       *float64
	Stability         *float64
	AffectInterrupt   *bool
	SignalFilterAudio *bool
	SignalFilterImage *bool
	SignalFilterText  *bool
}

// Ptr returns a pointer to value for optional Config fields.
func Ptr[T any](value T) *T { return &value }

// Handle is an open Cortext engine instance.
type Handle struct {
	ptr uintptr
}

// EmbeddingResult is the JSON shape returned by embed helpers.
type EmbeddingResult struct {
	Embedding []float32 `json:"embedding"`
	Dimension int       `json:"dimension"`
}

// Media is caller source media stored as the signal's payload in place of the
// canonical input (text, PCM or pixels), which is still what the signal is
// encoded from. Nil or empty Data stores the canonical input. MimeType is
// required with Data; a text/* payload is used as text (keyword index,
// standing memories, packet text), any other MIME type is opaque.
type Media struct {
	Data     []byte
	MimeType string
}

// Retention controls whether an input is naturally gated, committed, bounded,
// or used only for retrieval. Its zero value is Natural.
type Retention int

const (
	RetentionNatural Retention = iota
	RetentionDurable
	RetentionBoundary
	RetentionEphemeral
)

// ProcessOptions configures JSON process result payloads.
type ProcessOptions struct {
	OmitEmbedding bool
	// Retention is Natural when zero-value / omitted.
	Retention Retention
	// EvidenceBudgetBytes is the evidence budget for the returned packet, in
	// bytes. Zero (omitted) returns recalled memories whole. A positive value
	// fits standing_memory plus retrieved_memory (with attached neighbours)
	// within it, text counted by its UTF-8 bytes and other payloads as 480
	// bytes each; grouped memories keep their members most similar to the
	// query, and more distinct memories are kept trimmed before lower-ranked
	// ones are left out. Convert a token budget with the reader's tokenizer
	// rate (8,000 tokens at 4.35 chars/token is 34,800).
	EvidenceBudgetBytes uint64
	// ReferenceTime is the query reference time, read only by
	// RetentionEphemeral calls. The zero value leaves retrieval unchanged. Set,
	// the long-term memories nearest that time (past or future) join the
	// retrieval candidates; nothing is dropped for being later unless AsOf is
	// set. It is sent at millisecond precision and must not precede the Unix
	// epoch.
	ReferenceTime time.Time
	// AsOf additionally hides memories that start after ReferenceTime (and
	// later turns or restatements attached to retrieved ones). It requires a
	// non-zero ReferenceTime.
	AsOf bool
}

// Version returns the native library version string.
func Version() string {
	if err := loadLibrary(); err != nil {
		return ""
	}
	return fnVersion()
}

// LastError returns the last error produced by this OS thread's C API calls.
// Note: goroutine migration between calls can lose thread-local error text;
// prefer the error returned from each method when available.
func LastError() string {
	if err := loadLibrary(); err != nil {
		return err.Error()
	}
	return fnLastError()
}

// New opens a Cortext instance at dbPath (file path or ":memory:").
// cfg may be nil for all native defaults.
//
// The native library is loaded via EnsureAssets (augmem/cortext.cpp release
// tarball). Release natives from v3.0.0 on do not embed weights and require
// EmbeddingGemma-2 Q8_0 (embeddinggemma-2-Q8_0.gguf) plus its sibling
// multimodal projector (mmproj-embeddinggemma-2-Q8_0.gguf). Set
// CORTEXT_GEMMA2_MODEL_PATH, CORTEXT_GEMMA2_MMPROJ_PATH, or CORTEXT_MODEL_DIR
// to override model resolution; when both CORTEXT_GEMMA2_MODEL_PATH and
// CORTEXT_MODEL_DIR are unset, New automatically materializes both GGUF files
// via MaterializeModel and passes their paths to the native during creation.
func New(dbPath string, cfg *Config) (*Handle, error) {
	if err := loadLibrary(); err != nil {
		return nil, err
	}

	if err := checkConfigForNative(nativeConfigStructSize()); err != nil {
		return nil, err
	}

	restore, err := ensureModelEnv()
	if err != nil {
		return nil, err
	}
	defer restore()

	var nativeCfg nativeConfig
	nativeCfg.StructSize = unsafe.Sizeof(nativeCfg)
	fnConfigInit(&nativeCfg)

	if cfg != nil {
		if cfg.Focus != nil {
			nativeCfg.Focus = *cfg.Focus
		}
		if cfg.Sensitivity != nil {
			nativeCfg.Sensitivity = *cfg.Sensitivity
		}
		if cfg.Stability != nil {
			nativeCfg.Stability = *cfg.Stability
		}
		if cfg.AffectInterrupt != nil {
			nativeCfg.AffectInterrupt = boolToCInt(*cfg.AffectInterrupt)
		}
		if cfg.SignalFilterAudio != nil {
			nativeCfg.SignalFilterAudioEnabled = boolToCInt(*cfg.SignalFilterAudio)
		}
		if cfg.SignalFilterImage != nil {
			nativeCfg.SignalFilterImageEnabled = boolToCInt(*cfg.SignalFilterImage)
		}
		if cfg.SignalFilterText != nil {
			nativeCfg.SignalFilterTextEnabled = boolToCInt(*cfg.SignalFilterText)
		}
	}

	handle := fnCreateWithConfig(&nativeCfg, dbPath)
	if handle == 0 {
		return nil, lastError()
	}

	result := &Handle{ptr: handle}
	runtime.SetFinalizer(result, func(h *Handle) {
		h.Close()
	})
	return result, nil
}

// Close frees the native handle. Safe to call multiple times.
func (h *Handle) Close() {
	if h == nil || h.ptr == 0 {
		return
	}
	fnFree(h.ptr)
	h.ptr = 0
	runtime.SetFinalizer(h, nil)
}

func (h *Handle) ProcessTextJSON(text string, sourceID string) ([]byte, error) {
	return h.ProcessTextJSONWithOptions(text, sourceID, nil)
}

func (h *Handle) ProcessTextJSONWithOptions(text string, sourceID string, options *ProcessOptions) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	nativeOptions, err := makeNativeProcessOptions(options)
	if err != nil {
		return nil, err
	}
	raw := fnProcessTextJSONOpts(h.ptr, text, sourceID, &nativeOptions)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) ProcessText(text string, sourceID string) (map[string]any, error) {
	return decodeJSONObject(h.ProcessTextJSON(text, sourceID))
}

func (h *Handle) ProcessTextWithOptions(text string, sourceID string, options *ProcessOptions) (map[string]any, error) {
	return decodeJSONObject(h.ProcessTextJSONWithOptions(text, sourceID, options))
}

// ProcessTextWithMediaJSON processes text and stores media (see Media) as the
// signal's payload in place of the text. Nil or empty media stores the text.
func (h *Handle) ProcessTextWithMediaJSON(text string, sourceID string, media *Media) ([]byte, error) {
	return h.ProcessTextWithMediaJSONWithOptions(text, sourceID, media, nil)
}

// ProcessTextWithMediaJSONWithOptions is ProcessTextWithMediaJSON with
// ProcessOptions (embedding, retention, evidence budget, reference time).
func (h *Handle) ProcessTextWithMediaJSONWithOptions(text string, sourceID string, media *Media, options *ProcessOptions) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	if !hasProcessTextMedia {
		return nil, errors.New("native library does not support text media processing")
	}
	nativeMedia, keep := makeNativeMedia(media)
	nativeOptions, err := makeNativeProcessOptions(options)
	if err != nil {
		return nil, err
	}
	raw := fnProcessTextMediaOpts(h.ptr, text, sourceID, &nativeMedia, &nativeOptions)
	runtime.KeepAlive(keep)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

// ProcessTextWithMedia is ProcessTextWithMediaJSON decoded into a map.
func (h *Handle) ProcessTextWithMedia(text string, sourceID string, media *Media) (map[string]any, error) {
	return decodeJSONObject(h.ProcessTextWithMediaJSON(text, sourceID, media))
}

// ProcessTextWithMediaAndOptions is ProcessTextWithMediaJSONWithOptions
// decoded into a map.
func (h *Handle) ProcessTextWithMediaAndOptions(text string, sourceID string, media *Media, options *ProcessOptions) (map[string]any, error) {
	return decodeJSONObject(h.ProcessTextWithMediaJSONWithOptions(text, sourceID, media, options))
}

func (h *Handle) EmbedTextJSON(text string) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	raw := fnEmbedTextJSON(h.ptr, text)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) EmbedText(text string) ([]float32, error) {
	result, err := decodeEmbeddingResult(h.EmbedTextJSON(text))
	if err != nil {
		return nil, err
	}
	return result.Embedding, nil
}

func (h *Handle) ProcessAudioJSON(pcm []float32, sourceID string) ([]byte, error) {
	return h.ProcessAudioJSONWithOptions(pcm, sourceID, nil)
}

func (h *Handle) ProcessAudioJSONWithOptions(pcm []float32, sourceID string, options *ProcessOptions) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	nativeOptions, err := makeNativeProcessOptions(options)
	if err != nil {
		return nil, err
	}
	raw := fnProcessAudioJSONOpts(h.ptr, float32Ptr(pcm), uintptr(len(pcm)), sourceID, &nativeOptions)
	runtime.KeepAlive(pcm)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) ProcessAudioWithMediaJSON(pcm []float32, sourceID string, media *Media) ([]byte, error) {
	return h.ProcessAudioWithMediaJSONWithOptions(pcm, sourceID, media, nil)
}

func (h *Handle) ProcessAudioWithMediaJSONWithOptions(pcm []float32, sourceID string, media *Media, options *ProcessOptions) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	nativeMedia, keep := makeNativeMedia(media)
	nativeOptions, err := makeNativeProcessOptions(options)
	if err != nil {
		return nil, err
	}
	raw := fnProcessAudioMediaOpts(h.ptr, float32Ptr(pcm), uintptr(len(pcm)), sourceID, &nativeMedia, &nativeOptions)
	runtime.KeepAlive(pcm)
	runtime.KeepAlive(keep)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) ProcessAudio(pcm []float32, sourceID string) (map[string]any, error) {
	return decodeJSONObject(h.ProcessAudioJSON(pcm, sourceID))
}

func (h *Handle) ProcessAudioWithOptions(pcm []float32, sourceID string, options *ProcessOptions) (map[string]any, error) {
	return decodeJSONObject(h.ProcessAudioJSONWithOptions(pcm, sourceID, options))
}

func (h *Handle) ProcessAudioWithMedia(pcm []float32, sourceID string, media *Media) (map[string]any, error) {
	return decodeJSONObject(h.ProcessAudioWithMediaJSON(pcm, sourceID, media))
}

func (h *Handle) ProcessAudioWithMediaAndOptions(pcm []float32, sourceID string, media *Media, options *ProcessOptions) (map[string]any, error) {
	return decodeJSONObject(h.ProcessAudioWithMediaJSONWithOptions(pcm, sourceID, media, options))
}

func (h *Handle) EmbedAudioJSON(pcm []float32) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	raw := fnEmbedAudioJSON(h.ptr, float32Ptr(pcm), uintptr(len(pcm)))
	runtime.KeepAlive(pcm)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) EmbedAudio(pcm []float32) ([]float32, error) {
	result, err := decodeEmbeddingResult(h.EmbedAudioJSON(pcm))
	if err != nil {
		return nil, err
	}
	return result.Embedding, nil
}

func (h *Handle) ProcessImageJSON(data []byte, width int, height int, channels int, sourceID string) ([]byte, error) {
	return h.ProcessImageJSONWithOptions(data, width, height, channels, sourceID, nil)
}

func (h *Handle) ProcessImageJSONWithOptions(data []byte, width int, height int, channels int, sourceID string, options *ProcessOptions) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	if err := validateImageBuffer(data, width, height, channels); err != nil {
		return nil, err
	}
	nativeOptions, err := makeNativeProcessOptions(options)
	if err != nil {
		return nil, err
	}
	raw := fnProcessImageJSONOpts(
		h.ptr,
		bytePtr(data),
		int32(width),
		int32(height),
		int32(channels),
		sourceID,
		&nativeOptions,
	)
	runtime.KeepAlive(data)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) ProcessImageWithMediaJSON(data []byte, width int, height int, channels int, sourceID string, media *Media) ([]byte, error) {
	return h.ProcessImageWithMediaJSONWithOptions(data, width, height, channels, sourceID, media, nil)
}

func (h *Handle) ProcessImageWithMediaJSONWithOptions(data []byte, width int, height int, channels int, sourceID string, media *Media, options *ProcessOptions) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	if err := validateImageBuffer(data, width, height, channels); err != nil {
		return nil, err
	}
	nativeMedia, keep := makeNativeMedia(media)
	nativeOptions, err := makeNativeProcessOptions(options)
	if err != nil {
		return nil, err
	}
	raw := fnProcessImageMediaOpts(
		h.ptr,
		bytePtr(data),
		int32(width),
		int32(height),
		int32(channels),
		sourceID,
		&nativeMedia,
		&nativeOptions,
	)
	runtime.KeepAlive(data)
	runtime.KeepAlive(keep)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) ProcessImage(data []byte, width int, height int, channels int, sourceID string) (map[string]any, error) {
	return decodeJSONObject(h.ProcessImageJSON(data, width, height, channels, sourceID))
}

func (h *Handle) ProcessImageWithOptions(data []byte, width int, height int, channels int, sourceID string, options *ProcessOptions) (map[string]any, error) {
	return decodeJSONObject(h.ProcessImageJSONWithOptions(data, width, height, channels, sourceID, options))
}

func (h *Handle) ProcessImageWithMedia(data []byte, width int, height int, channels int, sourceID string, media *Media) (map[string]any, error) {
	return decodeJSONObject(h.ProcessImageWithMediaJSON(data, width, height, channels, sourceID, media))
}

func (h *Handle) ProcessImageWithMediaAndOptions(data []byte, width int, height int, channels int, sourceID string, media *Media, options *ProcessOptions) (map[string]any, error) {
	return decodeJSONObject(h.ProcessImageWithMediaJSONWithOptions(data, width, height, channels, sourceID, media, options))
}

func (h *Handle) EmbedImageJSON(data []byte, width int, height int, channels int) ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	if err := validateImageBuffer(data, width, height, channels); err != nil {
		return nil, err
	}
	raw := fnEmbedImageJSON(h.ptr, bytePtr(data), int32(width), int32(height), int32(channels))
	runtime.KeepAlive(data)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) EmbedImage(data []byte, width int, height int, channels int) ([]float32, error) {
	result, err := decodeEmbeddingResult(h.EmbedImageJSON(data, width, height, channels))
	if err != nil {
		return nil, err
	}
	return result.Embedding, nil
}

func (h *Handle) ConsolidateJSON() ([]byte, error) {
	if err := h.require(); err != nil {
		return nil, err
	}
	raw := fnConsolidateJSON(h.ptr)
	runtime.KeepAlive(h)
	return takeJSONString(raw)
}

func (h *Handle) Consolidate() (map[string]any, error) {
	return decodeJSONObject(h.ConsolidateJSON())
}

func (h *Handle) Flush() error {
	if err := h.require(); err != nil {
		return err
	}
	status := fnFlush(h.ptr)
	runtime.KeepAlive(h)
	if status != 0 {
		return lastError()
	}
	return nil
}

func (h *Handle) Reset() error {
	if err := h.require(); err != nil {
		return err
	}
	status := fnReset(h.ptr)
	runtime.KeepAlive(h)
	if status != 0 {
		return lastError()
	}
	return nil
}

func (h *Handle) require() error {
	if h == nil || h.ptr == 0 {
		return errors.New("cortext handle is closed")
	}
	return nil
}

func validateImageBuffer(data []byte, width int, height int, channels int) error {
	if width <= 0 || height <= 0 || channels <= 0 {
		return errors.New("width, height, and channels must be positive")
	}
	const maxCInt = int64(1<<31 - 1)
	if int64(width) > maxCInt || int64(height) > maxCInt || int64(channels) > maxCInt {
		return errors.New("image dimensions exceed the native int range")
	}
	maxInt := int(^uint(0) >> 1)
	if width > maxInt/height || width*height > maxInt/channels {
		return errors.New("image dimensions overflow addressable memory")
	}
	expected := width * height * channels
	if len(data) < expected {
		return errors.New("image buffer is smaller than width * height * channels")
	}
	return nil
}

// keepAliveMedia holds Go memory referenced by a nativeMedia for the call.
type keepAliveMedia struct {
	data []byte
	mime []byte
}

func makeNativeMedia(media *Media) (nativeMedia, *keepAliveMedia) {
	if media == nil || len(media.Data) == 0 {
		return nativeMedia{}, nil
	}
	keep := &keepAliveMedia{
		data: media.Data,
		mime: append([]byte(media.MimeType), 0),
	}
	native := nativeMedia{
		Data:     &keep.data[0],
		Size:     uintptr(len(keep.data)),
		MimeType: &keep.mime[0],
	}
	return native, keep
}

// Layouts of cortext_process_json_options, newest first: reference time
// (engine v5 + #31), evidence budget (engine v5), retention (pre-v5 releases).
var nativeProcessOptionsLayouts = []uintptr{
	unsafe.Sizeof(nativeProcessOptions{}),
	unsafe.Offsetof(nativeProcessOptions{}.HasReferenceMs),
	unsafe.Offsetof(nativeProcessOptions{}.EvidenceBudgetBytes),
}

// initNativeProcessOptions returns options initialised by the engine in the
// newest layout it accepts. Pre-v5 engines only accept their exact struct
// size and clip anything else to the include_embedding prefix, which would
// silently drop retention, so each known layout is offered in turn.
func initNativeProcessOptions() nativeProcessOptions {
	var native nativeProcessOptions
	for _, size := range nativeProcessOptionsLayouts {
		native = nativeProcessOptions{StructSize: size}
		fnProcessJSONOptionsInit(&native)
		if native.StructSize == size {
			return native
		}
	}
	return native
}

// nativeIsEngineV5 reports whether the loaded engine reads the evidence-budget
// options layout, which arrived in engine v5 after procedural_enabled left
// cortext_config.
func nativeIsEngineV5() bool {
	return initNativeProcessOptions().StructSize >= unsafe.Offsetof(nativeProcessOptions{}.HasReferenceMs)
}

// makeNativeProcessOptions lays options out as cortext_process_json_options.
// A field the loaded engine cannot read is an error rather than silently
// ignored.
func makeNativeProcessOptions(options *ProcessOptions) (nativeProcessOptions, error) {
	native := initNativeProcessOptions()
	if options == nil {
		return native, nil
	}
	if options.OmitEmbedding {
		native.IncludeEmbedding = 0
	}
	if options.Retention != 0 {
		if native.StructSize < unsafe.Offsetof(native.Reserved)+unsafe.Sizeof(native.Reserved) {
			return native, errors.New("native library does not support process retention")
		}
		native.Retention = nativeRetention(options.Retention)
	}
	if options.EvidenceBudgetBytes != 0 {
		if native.StructSize < unsafe.Offsetof(native.EvidenceBudgetBytes)+unsafe.Sizeof(native.EvidenceBudgetBytes) {
			return native, errors.New("native library does not support the evidence budget")
		}
		native.EvidenceBudgetBytes = uintptr(options.EvidenceBudgetBytes)
	}
	if options.AsOf && options.ReferenceTime.IsZero() {
		return native, errors.New("ProcessOptions.AsOf requires a ReferenceTime")
	}
	if !options.ReferenceTime.IsZero() {
		ms := options.ReferenceTime.UnixMilli()
		if ms < 0 {
			return native, fmt.Errorf("ProcessOptions.ReferenceTime %s precedes the Unix epoch", options.ReferenceTime)
		}
		if native.StructSize < unsafe.Offsetof(native.ReferenceMs)+unsafe.Sizeof(native.ReferenceMs) {
			return native, errors.New("native library does not support the query reference time")
		}
		native.HasReferenceMs = 1
		native.AsOf = boolToCInt(options.AsOf)
		native.ReferenceMs = uint64(ms)
	}
	return native, nil
}

// nativeConfigStructSize probes the loaded native library's full
// cortext_config size using an oversized zero-initialized buffer so an
// older/larger native (e.g. v2's 64-byte struct) cannot write past the
// allocation.
func nativeConfigStructSize() uintptr {
	var probe struct {
		cfg nativeConfig
		_   [128]byte
	}
	fnConfigInit(&probe.cfg)
	return probe.cfg.StructSize
}

// checkConfigForNative rejects a loaded native whose cortext_config layout
// does not match the v3 ABI (48 bytes on 64-bit). Older v1/v2 natives expect
// a 64-byte struct with removed fields before signal_filter_*, so passing a
// v3 struct would write past the struct end or read shifted fields.
func checkConfigForNative(nativeSize uintptr) error {
	want := unsafe.Sizeof(nativeConfig{})
	if nativeSize != want {
		return fmt.Errorf(
			"incompatible native cortext_config ABI: native expects %d bytes, cortext.go/v3 uses %d bytes (load a v3.0.0+ native library)",
			nativeSize, want,
		)
	}
	return nil
}

func nativeRetention(retention Retention) int32 {
	switch retention {
	case RetentionDurable:
		return retentionDurableC
	case RetentionBoundary:
		return retentionBoundaryC
	case RetentionEphemeral:
		return retentionEphemeralC
	default:
		return retentionNaturalC
	}
}

func lastError() error {
	msg := ""
	if fnLastError != nil {
		msg = fnLastError()
	}
	if msg == "" {
		return errors.New("cortext call failed")
	}
	return errors.New(msg)
}

func decodeJSONObject(payload []byte, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if unmarshalErr := json.Unmarshal(payload, &out); unmarshalErr != nil {
		return nil, unmarshalErr
	}
	return out, nil
}

func decodeEmbeddingResult(payload []byte, err error) (EmbeddingResult, error) {
	if err != nil {
		return EmbeddingResult{}, err
	}
	var out EmbeddingResult
	if unmarshalErr := json.Unmarshal(payload, &out); unmarshalErr != nil {
		return EmbeddingResult{}, unmarshalErr
	}
	return out, nil
}

var createEnvMu sync.Mutex

type savedEnv struct {
	key string
	val string
	had bool
}

func restoreSavedEnvs(saved []savedEnv) {
	for i := len(saved) - 1; i >= 0; i-- {
		s := saved[i]
		if s.had {
			_ = setNativeEnv(s.key, s.val)
		} else {
			_ = unsetNativeEnv(s.key)
		}
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ensureModelEnv validates CORTEXT_GEMMA2_MODEL_PATH, CORTEXT_GEMMA2_MMPROJ_PATH,
// and CORTEXT_MODEL_DIR when set by the caller. When both
// CORTEXT_GEMMA2_MODEL_PATH and CORTEXT_MODEL_DIR are unset, it automatically
// materializes EmbeddingGemma-2 Q8_0 and its sibling mmproj into the model cache
// and sets CORTEXT_GEMMA2_MODEL_PATH (plus CORTEXT_GEMMA2_MMPROJ_PATH when unset)
// under createEnvMu until the returned restore function is called.
//
// On Windows the native CRT's getenv may not see os.Setenv alone, so effective
// paths are pushed through the CRT putenv path (see setNativeEnv).
func ensureModelEnv() (func(), error) {
	createEnvMu.Lock()
	attemptedMaterialize := false
	for {
		modelPath, hasModel := os.LookupEnv("CORTEXT_GEMMA2_MODEL_PATH")
		mmprojPath, hasMmproj := os.LookupEnv("CORTEXT_GEMMA2_MMPROJ_PATH")
		modelDir, hasDir := os.LookupEnv("CORTEXT_MODEL_DIR")

		if modelPath != "" {
			if st, err := os.Stat(modelPath); err != nil || st.IsDir() {
				createEnvMu.Unlock()
				return nil, fmt.Errorf("CORTEXT_GEMMA2_MODEL_PATH is missing or not a file: %s", modelPath)
			}
		}
		if mmprojPath != "" {
			if st, err := os.Stat(mmprojPath); err != nil || st.IsDir() {
				createEnvMu.Unlock()
				return nil, fmt.Errorf("CORTEXT_GEMMA2_MMPROJ_PATH is missing or not a file: %s", mmprojPath)
			}
		}
		if modelDir != "" {
			if st, err := os.Stat(modelDir); err != nil || !st.IsDir() {
				createEnvMu.Unlock()
				return nil, fmt.Errorf("CORTEXT_MODEL_DIR is missing or not a directory: %s", modelDir)
			}
		}

		var matModel, matMmproj string
		if modelPath == "" && modelDir == "" {
			cacheDir, err := modelCacheDir(":memory:")
			if err != nil {
				createEnvMu.Unlock()
				return nil, err
			}
			if paths, ok := cachedMaterialized(cacheDir); ok {
				matModel = paths.modelPath
				matMmproj = paths.mmprojPath
			} else if !attemptedMaterialize {
				attemptedMaterialize = true
				createEnvMu.Unlock()
				if _, err := materializeModelPaths(":memory:"); err != nil {
					return nil, err
				}
				createEnvMu.Lock()
				continue
			} else {
				createEnvMu.Unlock()
				return nil, errors.New("materialized EmbeddingGemma-2 model files disappeared from cache")
			}
		}

		saved := []savedEnv{
			{key: "CORTEXT_GEMMA2_MODEL_PATH", val: modelPath, had: hasModel},
			{key: "CORTEXT_GEMMA2_MMPROJ_PATH", val: mmprojPath, had: hasMmproj},
			{key: "CORTEXT_MODEL_DIR", val: modelDir, had: hasDir},
		}
		desired := []struct {
			key string
			val string
		}{
			{"CORTEXT_GEMMA2_MODEL_PATH", firstNonEmpty(modelPath, matModel)},
			{"CORTEXT_GEMMA2_MMPROJ_PATH", firstNonEmpty(mmprojPath, matMmproj)},
			{"CORTEXT_MODEL_DIR", modelDir},
		}

		for _, item := range desired {
			var err error
			if item.val != "" {
				err = setNativeEnv(item.key, item.val)
			} else {
				err = unsetNativeEnv(item.key)
			}
			if err != nil {
				restoreSavedEnvs(saved)
				createEnvMu.Unlock()
				return nil, err
			}
		}

		var once sync.Once
		return func() {
			once.Do(func() {
				restoreSavedEnvs(saved)
				createEnvMu.Unlock()
			})
		}, nil
	}
}
