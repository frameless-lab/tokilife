package studio

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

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

func (s *StudioServer) refPackStatusPayload() map[string]any {
	cfg := loadRefPackConfig()
	lib := s.libraryPayload()
	scenesCount := 0
	outfitsCount := 0
	if counts, ok := lib["counts"].(map[string]int); ok {
		scenesCount = counts["scenes"]
		outfitsCount = counts["outfits"]
	}
	libReady := scenesCount >= 24 && outfitsCount >= 18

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

	s.refPack.mu.Lock()
	if s.refPack.Status == "downloading" || s.refPack.Status == "extracting" {
		s.refPack.mu.Unlock()
		writeJSON(w, http.StatusOK, s.refPackStatusPayload())
		return
	}
	s.refPack.Status = "downloading"
	s.refPack.DownloadedBytes = 0
	s.refPack.TotalBytes = cfg.ExpectedBytes
	s.refPack.Progress = 0
	s.refPack.Error = ""
	s.refPack.SourceUsed = ""
	s.refPack.mu.Unlock()

	s.jobsWG.Add(1)
	go func() {
		defer s.jobsWG.Done()
		s.runRefPackDownload(s.jobsCtx, urls, cfg.ExpectedBytes)
	}()

	writeJSON(w, http.StatusAccepted, s.refPackStatusPayload())
}

func (s *StudioServer) runRefPackDownload(ctx context.Context, urls []string, expectedBytes int64) {
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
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

		tmpZip, err := s.downloadZipWithValidation(ctx, client, u, expectedBytes)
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

func (s *StudioServer) downloadZipWithValidation(ctx context.Context, client *http.Client, urlStr string, expectedBytes int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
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

	// Read first 4 bytes to verify ZIP magic header PK\x03\x04 before buffering the whole file.
	magic := make([]byte, 4)
	n, err := io.ReadFull(resp.Body, magic)
	if err != nil || n < 4 || !bytes.Equal(magic, []byte{0x50, 0x4b, 0x03, 0x04}) {
		return "", errors.New("下载内容校验失败：文件头不是有效的 ZIP 归档（可能返回了错误页面）")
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

	tmpDir := s.refPackTargetDir()
	_ = os.MkdirAll(tmpDir, 0o755)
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
		nr, rerr := resp.Body.Read(buf)
		if nr > 0 {
			if _, werr := tmpFile.Write(buf[:nr]); werr != nil {
				return "", werr
			}
			downloaded += int64(nr)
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

	tmpDir := s.refPackTargetDir()
	if mkErr := os.MkdirAll(tmpDir, 0o755); mkErr != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("无法创建参考库目录: %v", mkErr))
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
	s.refPack.Progress = 100
	s.refPack.TargetDir = targetDir
	s.refPack.OutfitsImported = outfitsCnt
	s.refPack.ScenesImported = scenesCnt
	s.refPack.Error = ""
	s.refPack.mu.Unlock()

	res := s.refPackStatusPayload()
	res["library"] = s.libraryPayload()
	writeJSON(w, http.StatusOK, res)
}

func (s *StudioServer) extractAndMountRefPack(zipPath string) (outfitsCount int, scenesCount int, targetDir string, err error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, 0, "", fmt.Errorf("ZIP 归档已损坏或无法打开: %w", err)
	}
	defer func() { _ = zr.Close() }()

	// Detect optional single top-level wrapper folder (e.g., tokilife-studio-references/outfits/...).
	prefix := ""
	hasDirect := false
	for _, zf := range zr.File {
		norm := strings.TrimPrefix(filepath.ToSlash(zf.Name), "./")
		if strings.HasPrefix(norm, "outfits/") || strings.HasPrefix(norm, "scenes/") {
			hasDirect = true
			break
		}
	}
	if !hasDirect {
		for _, zf := range zr.File {
			norm := strings.TrimPrefix(filepath.ToSlash(zf.Name), "./")
			parts := strings.Split(norm, "/")
			if len(parts) >= 3 && (parts[1] == "outfits" || parts[1] == "scenes") {
				prefix = parts[0] + "/"
				break
			}
		}
	}

	targetDir = s.refPackTargetDir()
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return 0, 0, "", fmt.Errorf("无法创建参考库目录: %w", err)
	}
	cleanTarget := filepath.Clean(targetDir)

	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		norm := strings.TrimPrefix(filepath.ToSlash(zf.Name), "./")
		if prefix != "" {
			if !strings.HasPrefix(norm, prefix) {
				continue
			}
			norm = strings.TrimPrefix(norm, prefix)
		}
		if norm == "" || strings.Contains(norm, "..") {
			continue
		}
		destPath := filepath.Clean(filepath.Join(cleanTarget, filepath.FromSlash(norm)))
		if !strings.HasPrefix(destPath, cleanTarget+string(filepath.Separator)) {
			return 0, 0, "", fmt.Errorf("检测到非法归档路径: %s", zf.Name)
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return 0, 0, "", err
		}
		rc, err := zf.Open()
		if err != nil {
			return 0, 0, "", err
		}
		data, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			return 0, 0, "", rerr
		}
		if err := media.WriteBytesAtomic(destPath, data); err != nil {
			return 0, 0, "", err
		}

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
