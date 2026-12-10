package cortext

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

const (
	modelAssetName  = "embeddinggemma-2-GGUF/embeddinggemma-2-Q8_0.gguf"
	mmprojAssetName = "embeddinggemma-2-GGUF/mmproj-embeddinggemma-2-Q8_0.gguf"
)

type modelManifest struct {
	Schema  string       `json:"schema"`
	Assets  []modelAsset `json:"assets"`
	Version string       `json:"cortext_version"`
}

type modelAsset struct {
	Filename string       `json:"filename"`
	Role     string       `json:"role,omitempty"`
	SHA256   string       `json:"sha256"`
	Size     int64        `json:"size,omitempty"`
	Chunks   []modelChunk `json:"chunks,omitempty"`
}

type modelChunk struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size,omitempty"`
	SHA256   string `json:"sha256"`
}

type materializedPaths struct {
	modelPath  string
	mmprojPath string
}

var (
	materializeMu    sync.Mutex
	materializedOnce sync.Map // cacheDir -> materializedPaths
)

// MaterializeModel reassembles EmbeddingGemma-2 Q8_0 (embeddinggemma-2-Q8_0.gguf)
// and its sibling multimodal projector (mmproj-embeddinggemma-2-Q8_0.gguf) from
// the release asset tree (models/manifest.json, schema augmem.cortext.models.v2)
// into a local cache and returns the full backbone .gguf path.
//
// Release natives from v3.0.0 on do not embed weights; New calls MaterializeModel
// automatically when CORTEXT_GEMMA2_MODEL_PATH and CORTEXT_MODEL_DIR are both
// unset.
//
// Chunks always come from EnsureAssets() (augmem/cortext.cpp release tarball).
//
// Cache location (first match wins):
//  1. CORTEXT_MODEL_CACHE_DIR
//  2. sibling of dbPath: <dir(dbPath)>/.cortext-assets (when dbPath is a file path)
//  3. user cache under augmem/cortext/models (for ":memory:" or empty dbPath)
func MaterializeModel(dbPath string) (string, error) {
	paths, err := materializeModelPaths(dbPath)
	if err != nil {
		return "", err
	}
	return paths.modelPath, nil
}

func materializeModelPaths(dbPath string) (materializedPaths, error) {
	cacheDir, err := modelCacheDir(dbPath)
	if err != nil {
		return materializedPaths{}, err
	}
	if paths, ok := cachedMaterialized(cacheDir); ok {
		return paths, nil
	}

	materializeMu.Lock()
	defer materializeMu.Unlock()

	if paths, ok := cachedMaterialized(cacheDir); ok {
		return paths, nil
	}

	root, err := EnsureAssets()
	if err != nil {
		return materializedPaths{}, err
	}
	modelsRoot := modelsRootFromAssets(root)

	paths, err := materializeModelLocked(cacheDir, modelsRoot)
	if err != nil {
		return materializedPaths{}, err
	}
	materializedOnce.Store(cacheDir, paths)
	return paths, nil
}

func cachedMaterialized(cacheDir string) (materializedPaths, bool) {
	v, ok := materializedOnce.Load(cacheDir)
	if !ok {
		return materializedPaths{}, false
	}
	paths, ok := v.(materializedPaths)
	if !ok || paths.modelPath == "" || paths.mmprojPath == "" {
		materializedOnce.Delete(cacheDir)
		return materializedPaths{}, false
	}
	for _, p := range []string{paths.modelPath, paths.mmprojPath} {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			materializedOnce.Delete(cacheDir)
			return materializedPaths{}, false
		}
	}
	return paths, true
}

func materializeModelLocked(cacheDir, modelsRoot string) (materializedPaths, error) {
	manifest, err := loadModelManifest(modelsRoot)
	if err != nil {
		return materializedPaths{}, err
	}
	modelAsset, err := findModelAsset(manifest, modelAssetName)
	if err != nil {
		return materializedPaths{}, err
	}
	mmprojAsset, err := findModelAsset(manifest, mmprojAssetName)
	if err != nil {
		return materializedPaths{}, err
	}
	modelPath, err := materializeAsset(cacheDir, modelsRoot, modelAsset)
	if err != nil {
		return materializedPaths{}, err
	}
	mmprojPath, err := materializeAsset(cacheDir, modelsRoot, mmprojAsset)
	if err != nil {
		return materializedPaths{}, err
	}
	return materializedPaths{
		modelPath:  modelPath,
		mmprojPath: mmprojPath,
	}, nil
}

// materializeAsset installs one manifest asset under cacheDir and returns its
// path. The source is the assembled file in modelsRoot when its size and SHA-256
// match, otherwise its declared chunks, each size- and checksum-verified and
// reassembled atomically.
func materializeAsset(cacheDir, modelsRoot string, asset *modelAsset) (string, error) {
	dest := filepath.Join(cacheDir, filepath.FromSlash(asset.Filename))
	if ok, _ := fileMatchesSpec(dest, asset.Size, asset.SHA256); ok {
		return dest, nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	assembled := filepath.Join(modelsRoot, filepath.FromSlash(asset.Filename))
	useAssembled, _ := fileMatchesSpec(assembled, asset.Size, asset.SHA256)
	if !useAssembled && len(asset.Chunks) == 0 {
		return "", fmt.Errorf("cortext model asset %s is missing and has no chunks declared", asset.Filename)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dest), ".cortext-model-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	hasher := sha256.New()
	writer := io.MultiWriter(tmp, hasher)
	var written int64
	if useAssembled {
		n, err := copyFileCount(writer, assembled)
		if err != nil {
			return "", fmt.Errorf("read model asset %s: %w", asset.Filename, err)
		}
		written = n
	} else {
		for _, chunk := range asset.Chunks {
			chunkPath := filepath.Join(modelsRoot, filepath.FromSlash(chunk.Filename))
			st, err := os.Stat(chunkPath)
			if err != nil {
				if os.IsNotExist(err) {
					return "", fmt.Errorf("cortext model chunk missing: %s", chunk.Filename)
				}
				return "", fmt.Errorf("stat model chunk %s: %w", chunk.Filename, err)
			}
			if st.IsDir() {
				return "", fmt.Errorf("cortext model chunk is a directory: %s", chunk.Filename)
			}
			if chunk.Size > 0 && st.Size() != chunk.Size {
				return "", fmt.Errorf("cortext model chunk size mismatch: %s (got %d want %d)", chunk.Filename, st.Size(), chunk.Size)
			}
			chunkHasher := sha256.New()
			n, err := copyFileCount(io.MultiWriter(writer, chunkHasher), chunkPath)
			if err != nil {
				return "", fmt.Errorf("read model chunk %s: %w", chunk.Filename, err)
			}
			if chunk.Size > 0 && n != chunk.Size {
				return "", fmt.Errorf("cortext model chunk size mismatch: %s (got %d want %d)", chunk.Filename, n, chunk.Size)
			}
			chunkSum := hex.EncodeToString(chunkHasher.Sum(nil))
			if chunkSum != chunk.SHA256 {
				return "", fmt.Errorf("cortext model chunk checksum mismatch: %s (got %s want %s)", chunk.Filename, chunkSum, chunk.SHA256)
			}
			written += n
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if asset.Size > 0 && written != asset.Size {
		return "", fmt.Errorf("cortext model %s size mismatch: got %d want %d", asset.Filename, written, asset.Size)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != asset.SHA256 {
		return "", fmt.Errorf("cortext model %s checksum mismatch: got %s want %s", asset.Filename, actual, asset.SHA256)
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		if copyErr := copyPath(tmpPath, dest); copyErr != nil {
			return "", fmt.Errorf("install model %s: %v / %w", asset.Filename, err, copyErr)
		}
		_ = os.Remove(tmpPath)
	}
	return dest, nil
}

func loadModelManifest(modelsRoot string) (*modelManifest, error) {
	path := filepath.Join(modelsRoot, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cortext model manifest unreadable: %w", err)
	}
	var manifest modelManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("cortext model manifest invalid: %w", err)
	}
	return &manifest, nil
}

func findModelAsset(manifest *modelManifest, filename string) (*modelAsset, error) {
	for i := range manifest.Assets {
		if manifest.Assets[i].Filename == filename {
			return &manifest.Assets[i], nil
		}
	}
	return nil, fmt.Errorf("cortext model asset not declared: %s", filename)
}

func modelCacheDir(dbPath string) (string, error) {
	if env := os.Getenv("CORTEXT_MODEL_CACHE_DIR"); env != "" {
		return filepath.Abs(env)
	}
	if dbPath != "" && dbPath != ":memory:" {
		abs, err := filepath.Abs(dbPath)
		if err == nil {
			return filepath.Join(filepath.Dir(abs), ".cortext-assets"), nil
		}
	}
	if dir, err := defaultUserModelCache(); err == nil {
		return dir, nil
	}
	return filepath.Join(os.TempDir(), "augmem", "cortext", "models"), nil
}

func defaultUserModelCache() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Caches", "augmem", "cortext", "models"), nil
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(base, "augmem", "cortext", "models"), nil
	default:
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			base = filepath.Join(home, ".cache")
		}
		return filepath.Join(base, "augmem", "cortext", "models"), nil
	}
}

func fileMatchesSpec(path string, wantSize int64, wantSHA string) (bool, string) {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false, ""
	}
	if wantSize > 0 && st.Size() != wantSize {
		return false, ""
	}
	return fileHasSHA256(path, wantSHA)
}

func fileHasSHA256(path, want string) (bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return false, ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, ""
	}
	got := hex.EncodeToString(h.Sum(nil))
	return got == want, got
}

func copyFileCount(w io.Writer, path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(w, f)
}

func copyPath(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}
