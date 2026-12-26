package studio

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

// RefPackConfig defines the remote download sources for the full Studio reference pack.
type RefPackConfig struct {
	PackName      string `json:"pack_name"`
	ExpectedBytes int64  `json:"expected_bytes"`
	PrimaryURL    string `json:"primary_url"`
	MirrorURL     string `json:"mirror_url"`
}

type refThumbOutfit struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Label     string `json:"label"`
	RelPath   string `json:"rel_path"`
	ThumbFile string `json:"thumb_file"`
	ThumbURL  string `json:"thumb_url"`
	Bytes     int64  `json:"bytes"`
}

type refThumbScene struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	TimeSlot  string `json:"time_slot"`
	RelPath   string `json:"rel_path"`
	ThumbFile string `json:"thumb_file"`
	ThumbURL  string `json:"thumb_url"`
	Bytes     int64  `json:"bytes"`
}

type refThumbIndex struct {
	Version string           `json:"version"`
	Outfits []refThumbOutfit `json:"outfits"`
	Scenes  []refThumbScene  `json:"scenes"`
}

const (
	defaultRefPackDownloadTimeout  = 3 * time.Minute
	defaultRefPackMaxDownloadBytes = 256 << 20 // 256 MiB
	defaultRefPackMaxZipEntries    = 500
	defaultRefPackMaxEntryBytes    = 25 << 20  // 25 MiB per extracted file
	defaultRefPackMaxTotalBytes    = 512 << 20 // 512 MiB total extracted size
)

type refPackLimits struct {
	DownloadTimeout  time.Duration
	MaxDownloadBytes int64
	MaxZipEntries    int
	MaxEntryBytes    int64
	MaxTotalBytes    int64
}

func (l refPackLimits) effective() refPackLimits {
	if l.DownloadTimeout <= 0 {
		l.DownloadTimeout = defaultRefPackDownloadTimeout
	}
	if l.MaxDownloadBytes <= 0 {
		l.MaxDownloadBytes = defaultRefPackMaxDownloadBytes
	}
	if l.MaxZipEntries <= 0 {
		l.MaxZipEntries = defaultRefPackMaxZipEntries
	}
	if l.MaxEntryBytes <= 0 {
		l.MaxEntryBytes = defaultRefPackMaxEntryBytes
	}
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = defaultRefPackMaxTotalBytes
	}
	return l
}

type refPackState struct {
	mu              sync.Mutex
	Status          string `json:"status"` // idle | downloading | extracting | ready | error
	DownloadedBytes int64  `json:"downloaded_bytes"`
	TotalBytes      int64  `json:"total_bytes"`
	Progress        int    `json:"progress"`
	SourceUsed      string `json:"source_used"`
	TargetDir       string `json:"target_dir"`
	Error           string `json:"error"`
	OutfitsImported int    `json:"outfits_imported"`
	ScenesImported  int    `json:"scenes_imported"`
	limits          refPackLimits
}

func (s *StudioServer) refPackEffectiveLimits() refPackLimits {
	s.refPack.mu.Lock()
	lim := s.refPack.limits
	s.refPack.mu.Unlock()
	return lim.effective()
}

func loadRefThumbIndex() (refThumbIndex, error) {
	raw, err := webui.RefThumbsFS.ReadFile("ref_thumbs/index.json")
	if err != nil {
		return refThumbIndex{}, err
	}
	var idx refThumbIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return refThumbIndex{}, err
	}
	for i := range idx.Outfits {
		idx.Outfits[i].ThumbURL = "/api/studio/ref-thumbs/file/" + strings.TrimPrefix(idx.Outfits[i].ThumbFile, "/")
	}
	for i := range idx.Scenes {
		idx.Scenes[i].ThumbURL = "/api/studio/ref-thumbs/file/" + strings.TrimPrefix(idx.Scenes[i].ThumbFile, "/")
	}
	return idx, nil
}

func loadRefPackConfig() RefPackConfig {
	cfg := RefPackConfig{
		PackName:      "tokilife-studio-references.zip",
		ExpectedBytes: 46713855,
		PrimaryURL:    "",
		MirrorURL:     "https://github.com/frameless-lab/tokilife/releases/download/v1.1.0/tokilife-studio-references.zip",
	}
	candidates := []string{
		filepath.Join("config", "studio_references.json"),
	}
	var fallbackCandidates = []string{
		filepath.Join("config", "studio_references.example.json"),
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "config", "studio_references.json"),
			filepath.Join(exeDir, "..", "config", "studio_references.json"),
		)
		fallbackCandidates = append(fallbackCandidates,
			filepath.Join(exeDir, "config", "studio_references.example.json"),
			filepath.Join(exeDir, "..", "config", "studio_references.example.json"),
		)
	}
	candidates = append(candidates, fallbackCandidates...)
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var fileCfg RefPackConfig
		if json.Unmarshal(raw, &fileCfg) == nil {
			if strings.TrimSpace(fileCfg.PackName) != "" {
				cfg.PackName = strings.TrimSpace(fileCfg.PackName)
			}
			if fileCfg.ExpectedBytes > 0 {
				cfg.ExpectedBytes = fileCfg.ExpectedBytes
			}
			cfg.PrimaryURL = strings.TrimSpace(fileCfg.PrimaryURL)
			if strings.TrimSpace(fileCfg.MirrorURL) != "" {
				cfg.MirrorURL = strings.TrimSpace(fileCfg.MirrorURL)
			}
			break
		}
	}
	if envPrimary := strings.TrimSpace(os.Getenv("TOKILIFE_REFPACK_PRIMARY_URL")); envPrimary != "" {
		cfg.PrimaryURL = envPrimary
	}
	if envMirror := strings.TrimSpace(os.Getenv("TOKILIFE_REFPACK_MIRROR_URL")); envMirror != "" {
		cfg.MirrorURL = envMirror
	}
	return cfg
}

func (s *StudioServer) refPackTargetDir() string {
	return filepath.Join(s.workPath(""), "references")
}

// Verify mounted originals, including whitebox cameras, independently of library counts.
func verifyRefImages(roots map[string]string, manifest map[string]string, want string) ([]byte, bool) {
	var selected []byte
	for rel, digest := range manifest {
		category, name, _ := strings.Cut(rel, "/")
		root := roots[category]
		if root == "" {
			return nil, false
		}
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return nil, false
		}
		h := sha256.New()
		var buf bytes.Buffer
		var dst io.Writer = h
		if rel == want {
			dst = io.MultiWriter(h, &buf)
		}
		_, err = io.Copy(dst, io.LimitReader(f, 64<<20))
		f.Close()
		if err != nil || fmt.Sprintf("%x", h.Sum(nil)) != digest {
			return nil, false
		}
		if rel == want {
			selected = buf.Bytes()
		}
	}
	return selected, want == "" || selected != nil
}

func (s *StudioServer) verifiedRefPack(want string) ([]byte, bool) {
	p, _ := s.settings.EffectiveLibraryPaths()
	return verifyMountedPack(p, want)
}

// ReferencePackReady checks the same mounted originals for the settings page.
func ReferencePackReady(p config.LibraryPaths) bool { _, ok := verifyMountedPack(p, ""); return ok }

func verifyMountedPack(p config.LibraryPaths, want string) ([]byte, bool) {
	return verifyRefImages(map[string]string{"outfits": p.OutfitsDir, "scenes": p.ScenesDir, "whitebox": p.WhiteboxDir}, refOriginals, want)
}

func (s *StudioServer) handleRefOriginal(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	w.Header().Set("Cache-Control", "no-store")
	if refOriginals[rel] != "" {
		if data, ok := s.verifiedRefPack(rel); ok {
			http.ServeContent(w, r, rel, time.Time{}, bytes.NewReader(data))
			return
		}
	}
	http.NotFound(w, r)
}

func (s *StudioServer) refPackStatusPayload() map[string]any {
	cfg := loadRefPackConfig()
	_, libReady := s.verifiedRefPack("")

	s.refPack.mu.Lock()
	defer s.refPack.mu.Unlock()
	status := s.refPack.Status

	if status == "" {
		if libReady {
			status = "ready"
		} else {
			status = "idle"
		}
	}
	totalBytes := s.refPack.TotalBytes
	if totalBytes <= 0 {
		totalBytes = cfg.ExpectedBytes
	}
	targetDir := s.refPack.TargetDir
	if targetDir == "" {
		targetDir = s.refPackTargetDir()
	}
	return map[string]any{
		"ok":                     true,
		"status":                 status,
		"downloaded_bytes":       s.refPack.DownloadedBytes,
		"total_bytes":            totalBytes,
		"progress":               s.refPack.Progress,
		"source_used":            s.refPack.SourceUsed,
		"target_dir":             targetDir,
		"error":                  s.refPack.Error,
		"outfits_imported":       s.refPack.OutfitsImported,
		"scenes_imported":        s.refPack.ScenesImported,
		"references_ready":       libReady,
		"pack_name":              cfg.PackName,
		"expected_bytes":         cfg.ExpectedBytes,
		"primary_url":            cfg.PrimaryURL,
		"mirror_url":             cfg.MirrorURL,
		"primary_url_configured": cfg.PrimaryURL != "",
	}
}

// GET /api/studio/ref-thumbs
func (s *StudioServer) handleRefThumbs(w http.ResponseWriter, r *http.Request) {
	idx, err := loadRefThumbIndex()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法读取内置缩略图索引")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"version": idx.Version,
		"outfits": idx.Outfits,
		"scenes":  idx.Scenes,
	})
}

// GET /api/studio/ref-thumbs/file/{category}/{filename}
func (s *StudioServer) handleRefThumbFile(w http.ResponseWriter, r *http.Request) {
	category := r.PathValue("category")
	filename := r.PathValue("filename")
	if (category != "outfits" && category != "scenes") ||
		strings.Contains(filename, "/") || strings.Contains(filename, "\\") || strings.Contains(filename, "..") ||
		!strings.HasSuffix(strings.ToLower(filename), ".webp") {
		writeError(w, http.StatusNotFound, "缩略图不存在")
		return
	}
	data, err := webui.RefThumbsFS.ReadFile("ref_thumbs/" + category + "/" + filename)
	if err != nil {
		writeError(w, http.StatusNotFound, "缩略图不存在")
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

// GET /api/studio/refpack/status
func (s *StudioServer) handleRefPackStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.refPackStatusPayload())
}

// POST /api/studio/refpack/download
func (s *StudioServer) handleRefPackDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	cfg := loadRefPackConfig()
	var urls []string
	if u := strings.TrimSpace(req.URL); u != "" {
		urls = append(urls, u)
	} else {
		if cfg.PrimaryURL != "" {
			urls = append(urls, cfg.PrimaryURL)
		}
		if cfg.MirrorURL != "" {
			urls = append(urls, cfg.MirrorURL)
		}
	}
	if len(urls) == 0 {
		writeError(w, http.StatusBadRequest, "未配置资源包下载地址，请使用「手动导入本地资源包 (.zip)」。")
		return
	}

	s.jobsMu.Lock()
	if s.closed {
		s.jobsMu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "Studio 服务正在关闭，无法开始下载。")
		return
	}
	s.refPack.mu.Lock()
	if s.refPack.Status == "downloading" || s.refPack.Status == "extracting" {
		s.refPack.mu.Unlock()
		s.jobsMu.Unlock()
		writeJSON(w, http.StatusOK, s.refPackStatusPayload())
		return
	}
	s.refPack.Status = "downloading"
	s.refPack.DownloadedBytes = 0
	s.refPack.TotalBytes = cfg.ExpectedBytes
	s.refPack.Progress = 0
	s.refPack.Error = ""
	s.refPack.SourceUsed = ""
	s.refPack.OutfitsImported, s.refPack.ScenesImported = 0, 0
	s.refPack.mu.Unlock()

	s.jobsWG.Add(1)
	s.jobsMu.Unlock()
	go func() {
		defer s.jobsWG.Done()
		defer func() {
			if r := recover(); r != nil {
				if s.logger != nil {
					s.logger.Error("studio refpack download panic", "panic", r, "stack", string(debug.Stack()))
				}
				s.refPack.mu.Lock()
				s.refPack.Status = "error"
				s.refPack.Error = "下载任务发生内部异常"
				s.refPack.mu.Unlock()
			}
		}()
		s.runRefPackDownload(s.jobsCtx, urls, cfg.ExpectedBytes)
	}()

	writeJSON(w, http.StatusAccepted, s.refPackStatusPayload())
}

func (s *StudioServer) runRefPackDownload(ctx context.Context, urls []string, expectedBytes int64) {
	limits := s.refPackEffectiveLimits()
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: limits.DownloadTimeout}
	}
	var lastErr error
	for _, u := range urls {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		s.refPack.mu.Lock()
		s.refPack.Status = "downloading"
		s.refPack.DownloadedBytes = 0
		s.refPack.TotalBytes = expectedBytes
		s.refPack.Progress = 0
		s.refPack.SourceUsed = u
		s.refPack.mu.Unlock()

		tmpZip, err := s.downloadZipWithValidation(ctx, client, u, expectedBytes, limits)
		if err != nil {
			lastErr = err
			continue
		}
		deferRemove := tmpZip
		s.refPack.mu.Lock()
		s.refPack.Status = "extracting"
		s.refPack.Progress = 100
		s.refPack.mu.Unlock()

		outfitsCnt, scenesCnt, targetDir, err := s.extractAndMountRefPack(tmpZip)
		_ = os.Remove(deferRemove)
		if err != nil {
			lastErr = err
			continue
		}
		s.refPack.mu.Lock()
		s.refPack.Status = "ready"
		s.refPack.TargetDir = targetDir
		s.refPack.OutfitsImported = outfitsCnt
		s.refPack.ScenesImported = scenesCnt
		s.refPack.Error = ""
		s.refPack.mu.Unlock()
		return
	}

	errMsg := "资源包下载失败"
	if lastErr != nil {
		errMsg = lastErr.Error()
	}
	s.refPack.mu.Lock()
	s.refPack.Status = "error"
	s.refPack.Error = errMsg
	s.refPack.mu.Unlock()
}

func (s *StudioServer) downloadZipWithValidation(ctx context.Context, client *http.Client, urlStr string, expectedBytes int64, limits refPackLimits) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, limits.DownloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", fmt.Errorf("无效的下载地址: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("网络请求失败（可检查代理或改用本地 .zip 导入）: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("下载源返回 HTTP %d（可能链接未就绪或需改用本地 .zip 导入）", resp.StatusCode)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/json") || strings.Contains(ct, "text/plain") {
		return "", fmt.Errorf("下载源返回了网页或文本（%s）而非 ZIP 文件，可能触发了登录或防盗链跳转", ct)
	}
	if resp.ContentLength > limits.MaxDownloadBytes {
		return "", fmt.Errorf("下载内容体积超限（%d 字节，上限 %d 字节）", resp.ContentLength, limits.MaxDownloadBytes)
	}

	// Wrap body with limit+1 so oversized streams are explicitly rejected rather than silently truncated.
	limitedBody := io.LimitReader(resp.Body, limits.MaxDownloadBytes+1)

	// Read first 4 bytes to verify ZIP magic header PK\x03\x04 before buffering the whole file.
	magic := make([]byte, 4)
	n, err := io.ReadFull(limitedBody, magic)
	if err != nil || n < 4 || !bytes.Equal(magic, []byte{0x50, 0x4b, 0x03, 0x04}) {
		return "", errors.New("下载内容校验失败：文件头不是有效的 ZIP 归档（可能返回了错误页面）")
	}
	if int64(n) > limits.MaxDownloadBytes {
		return "", fmt.Errorf("下载内容超过体积上限（最大 %d 字节）", limits.MaxDownloadBytes)
	}

	total := resp.ContentLength
	if total <= 0 {
		total = expectedBytes
	}
	s.refPack.mu.Lock()
	s.refPack.TotalBytes = total
	s.refPack.DownloadedBytes = int64(n)
	if total > 0 {
		s.refPack.Progress = int(int64(n) * 100 / total)
	}
	s.refPack.mu.Unlock()

	tmpDir, err := s.ensureSafeRefPackTargetDir()
	if err != nil {
		return "", fmt.Errorf("参考库目标目录不可用: %w", err)
	}
	tmpFile, err := os.CreateTemp(tmpDir, ".tokilife-refpack-*.zip")
	if err != nil {
		return "", fmt.Errorf("无法创建临时文件: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		_ = tmpFile.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(magic); err != nil {
		return "", err
	}
	buf := make([]byte, 64*1024)
	downloaded := int64(n)
	for {
		nr, rerr := limitedBody.Read(buf)
		if nr > 0 {
			downloaded += int64(nr)
			if downloaded > limits.MaxDownloadBytes {
				return "", fmt.Errorf("下载内容超过体积上限（最大 %d 字节）", limits.MaxDownloadBytes)
			}
			if _, werr := tmpFile.Write(buf[:nr]); werr != nil {
				return "", werr
			}
			s.refPack.mu.Lock()
			s.refPack.DownloadedBytes = downloaded
			if total > 0 {
				pct := int(downloaded * 100 / total)
				if pct > 99 {
					pct = 99
				}
				s.refPack.Progress = pct
			}
			s.refPack.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", fmt.Errorf("下载中断: %w", rerr)
		}
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

// POST /api/studio/refpack/import
func (s *StudioServer) handleRefPackImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("无效的上传请求（%v），请确认选择的是 .zip 资源包。", err))
		return
	}
	var filePart io.ReadCloser
	var fileName string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("读取上传表单失败: %v", err))
			return
		}
		if part.FormName() == "file" {
			filePart = part
			fileName = part.FileName()
			break
		}
		_ = part.Close()
	}
	if filePart == nil {
		writeError(w, http.StatusBadRequest, "未选择本地 .zip 资源包文件。")
		return
	}
	defer func() { _ = filePart.Close() }()

	magic := make([]byte, 4)
	n, err := io.ReadFull(filePart, magic)
	if err != nil || n < 4 || !bytes.Equal(magic, []byte{0x50, 0x4b, 0x03, 0x04}) {
		writeError(w, http.StatusBadRequest, "导入失败：所选文件不是有效的 ZIP 归档。")
		return
	}

	tmpDir, err := s.ensureSafeRefPackTargetDir()
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("参考库目标目录不安全: %v", err))
		return
	}
	tmpFile, err := os.CreateTemp(tmpDir, ".tokilife-import-*.zip")
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("无法创建临时解压文件: %v", err))
		return
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmpFile.Write(magic); err != nil {
		_ = tmpFile.Close()
		writeError(w, http.StatusInternalServerError, "写入临时文件失败。")
		return
	}
	if _, err := io.Copy(tmpFile, filePart); err != nil {
		_ = tmpFile.Close()
		writeError(w, http.StatusBadRequest, fmt.Sprintf("读取上传文件失败: %v", err))
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "关闭临时文件失败。")
		return
	}

	s.refPack.mu.Lock()
	s.refPack.Status = "extracting"
	s.refPack.Error = ""
	s.refPack.DownloadedBytes, s.refPack.Progress = 0, 0
	s.refPack.OutfitsImported, s.refPack.ScenesImported = 0, 0
	s.refPack.SourceUsed = "local_zip:" + safeFilename(fileName)
	s.refPack.mu.Unlock()

	outfitsCnt, scenesCnt, targetDir, err := s.extractAndMountRefPack(tmpPath)
	if err != nil {
		s.refPack.mu.Lock()
		s.refPack.Status = "error"
		s.refPack.Error = err.Error()
		s.refPack.mu.Unlock()
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.refPack.mu.Lock()
	s.refPack.Status = "ready"
	s.refPack.Progress = 0
	s.refPack.TargetDir = targetDir
	s.refPack.OutfitsImported = outfitsCnt
	s.refPack.ScenesImported = scenesCnt
	s.refPack.Error = ""
	s.refPack.mu.Unlock()

	res := s.refPackStatusPayload()
	res["library"] = s.libraryPayload()
	writeJSON(w, http.StatusOK, res)
}

func (s *StudioServer) ensureSafeRefPackTargetDir() (string, error) {
	workRoot := s.workPath("")
	if err := os.MkdirAll(workRoot, 0o755); err != nil {
		return "", fmt.Errorf("无法创建工作目录: %w", err)
	}
	targetDir, err := media.UnlinkedPath(workRoot, "references")
	if err != nil {
		return "", fmt.Errorf("参考库目录包含不允许的符号链接或重解析点: %w", err)
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", fmt.Errorf("无法创建参考库目录: %w", err)
	}
	// Re-verify after MkdirAll so any pre-existing junction/symlink is caught.
	targetDir, err = media.UnlinkedPath(workRoot, "references")
	if err != nil {
		return "", fmt.Errorf("参考库目录包含不允许的符号链接或重解析点: %w", err)
	}
	return filepath.Clean(targetDir), nil
}

func sanitizeRefPackZipEntryName(raw string) ([]string, bool, error) {
	if raw == "" || strings.ContainsAny(raw, "\\\x00:") {
		return nil, false, fmt.Errorf("检测到非法归档路径: %s", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return nil, false, fmt.Errorf("检测到非法归档路径: %s", raw)
	}
	trimmed := strings.TrimPrefix(raw, "./")
	isDir := strings.HasSuffix(trimmed, "/")
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		return nil, true, nil
	}
	parts := strings.Split(trimmed, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." || strings.ContainsAny(part, "\\\x00:") {
			return nil, false, fmt.Errorf("检测到非法归档路径: %s", raw)
		}
		cleanParts = append(cleanParts, part)
	}
	return cleanParts, isDir, nil
}

func (s *StudioServer) extractAndMountRefPack(zipPath string) (outfitsCount int, scenesCount int, targetDir string, err error) {
	limits := s.refPackEffectiveLimits()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, 0, "", fmt.Errorf("ZIP 归档已损坏或无法打开: %w", err)
	}
	defer func() { _ = zr.Close() }()

	if len(zr.File) > limits.MaxZipEntries {
		return 0, 0, "", fmt.Errorf("ZIP 条目数量超过上限（%d > %d）", len(zr.File), limits.MaxZipEntries)
	}

	// Pre-validate every entry for symlinks and Zip Slip before detecting prefix or extracting.
	type parsedEntry struct {
		zf    *zip.File
		parts []string
		isDir bool
	}
	parsed := make([]parsedEntry, 0, len(zr.File))
	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return 0, 0, "", fmt.Errorf("归档包含不允许的符号链接条目: %s", zf.Name)
		}
		parts, isDir, perr := sanitizeRefPackZipEntryName(zf.Name)
		if perr != nil {
			return 0, 0, "", perr
		}
		if zf.FileInfo().IsDir() {
			isDir = true
		}
		parsed = append(parsed, parsedEntry{zf: zf, parts: parts, isDir: isDir})
	}

	// Detect optional single top-level wrapper folder (e.g., tokilife-studio-references/outfits/...).
	wrapper := ""
	hasDirect := false
	for _, pe := range parsed {
		if len(pe.parts) >= 2 && (pe.parts[0] == "outfits" || pe.parts[0] == "scenes") {
			hasDirect = true
			break
		}
	}
	if !hasDirect {
		for _, pe := range parsed {
			if len(pe.parts) >= 3 && (pe.parts[1] == "outfits" || pe.parts[1] == "scenes") {
				wrapper = pe.parts[0]
				break
			}
		}
	}

	cleanTarget, err := s.ensureSafeRefPackTargetDir()
	if err != nil {
		return 0, 0, "", err
	}

	var totalExtracted int64
	for _, pe := range parsed {
		if pe.isDir {
			continue
		}
		parts := pe.parts
		if wrapper != "" {
			if len(parts) < 2 || parts[0] != wrapper {
				continue
			}
			parts = parts[1:]
		}
		if len(parts) == 0 {
			continue
		}

		// Reject symlinks/junctions anywhere along the target path or its parent chain.
		destPath, uerr := media.UnlinkedPath(cleanTarget, parts...)
		if uerr != nil {
			return 0, 0, "", fmt.Errorf("目标路径不安全或包含符号链接/重解析点 (%s): %w", pe.zf.Name, uerr)
		}
		if pe.zf.UncompressedSize64 > uint64(limits.MaxEntryBytes) {
			return 0, 0, "", fmt.Errorf("归档单文件解压体积超过上限（%s: %d > %d 字节）", pe.zf.Name, pe.zf.UncompressedSize64, limits.MaxEntryBytes)
		}

		rc, oerr := pe.zf.Open()
		if oerr != nil {
			return 0, 0, "", oerr
		}
		data, rerr := io.ReadAll(io.LimitReader(rc, limits.MaxEntryBytes+1))
		_ = rc.Close()
		if rerr != nil {
			return 0, 0, "", rerr
		}
		if int64(len(data)) > limits.MaxEntryBytes {
			return 0, 0, "", fmt.Errorf("归档单文件实际解压体积超过上限（%s > %d 字节）", pe.zf.Name, limits.MaxEntryBytes)
		}
		totalExtracted += int64(len(data))
		if totalExtracted > limits.MaxTotalBytes {
			return 0, 0, "", fmt.Errorf("归档累计解压体积超过上限（> %d 字节）", limits.MaxTotalBytes)
		}

		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return 0, 0, "", err
		}
		// Re-check after MkdirAll before writing to prevent writing through symlinks/junctions.
		destPath, uerr = media.UnlinkedPath(cleanTarget, parts...)
		if uerr != nil {
			return 0, 0, "", fmt.Errorf("目标路径不安全或包含符号链接/重解析点 (%s): %w", pe.zf.Name, uerr)
		}
		if err := media.WriteBytesAtomic(destPath, data); err != nil {
			return 0, 0, "", err
		}

		norm := strings.Join(parts, "/")
		ext := strings.ToLower(filepath.Ext(norm))
		if _, isImg := media.SupportedImageTypes[ext]; isImg {
			if strings.HasPrefix(norm, "outfits/") {
				outfitsCount++
			} else if strings.HasPrefix(norm, "scenes/") {
				scenesCount++
			}
		}
	}

	if outfitsCount == 0 || scenesCount == 0 {
		return 0, 0, "", fmt.Errorf("归档内缺少有效的 outfits/ 或 scenes/ 图片（检测到穿搭 %d 张，空镜 %d 张）", outfitsCount, scenesCount)
	}

	updates := map[string]string{
		"outfits_dir": filepath.Join(cleanTarget, "outfits"),
		"scenes_dir":  filepath.Join(cleanTarget, "scenes"),
	}
	wbDir := filepath.Join(cleanTarget, "whitebox")
	if st, statErr := os.Stat(wbDir); statErr == nil && st.IsDir() {
		updates["whitebox_dir"] = wbDir
	}
	if _, err := s.settings.SaveLibraryPaths(updates); err != nil {
		return 0, 0, "", fmt.Errorf("资源包已解压，但挂载素材库路径失败: %w", err)
	}
	return outfitsCount, scenesCount, cleanTarget, nil
}
