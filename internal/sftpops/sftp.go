package sftpops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/osadapter"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sshconn"
	"github.com/pkg/sftp"
)

type TransferResult struct {
	Operation        string        `json:"operation"`
	LocalPath        string        `json:"local_path"`
	RemotePath       string        `json:"remote_path"`
	BytesTransferred int64         `json:"bytes_transferred"`
	FilesTransferred int           `json:"files_transferred"`
	Duration         time.Duration `json:"duration"`
}

type FileEntry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Type     string    `json:"type"`
	Size     int64     `json:"size"`
	Mode     string    `json:"mode"`
	Modified time.Time `json:"modified"`
}

type TextReadResult struct {
	RemotePath string `json:"remote_path"`
	Content    string `json:"content"`
	TotalLines int    `json:"total_lines"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Truncated  bool   `json:"truncated"`
	TotalBytes int64  `json:"total_bytes"`
}

type Service struct {
	cfg config.SFTPConfig
}

func NewService(cfg config.SFTPConfig) *Service {
	return &Service{cfg: cfg}
}

func (svc *Service) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	t := svc.cfg.TransferTimeout.Std()
	if t <= 0 {
		t = 5 * time.Minute
	}
	return context.WithTimeout(ctx, t)
}

func (svc *Service) Upload(ctx context.Context, sess *sshconn.Session, localPath, remotePath string, createDirs, overwrite bool) (*TransferResult, error) {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return nil, err
	}

	localPath = config.ExpandPath(localPath)
	remotePath = osadapter.NormalizeRemotePath(remotePath)

	info, err := os.Stat(localPath)
	if err != nil {
		return nil, fmt.Errorf("stat local path %s: %w", localPath, err)
	}

	start := time.Now()
	if info.IsDir() {
		bytesTotal, filesTotal, err := svc.uploadDir(tctx, client, localPath, remotePath, overwrite)
		if err != nil {
			return nil, err
		}
		return &TransferResult{
			Operation:        "upload",
			LocalPath:        localPath,
			RemotePath:       remotePath,
			BytesTransferred: bytesTotal,
			FilesTransferred: filesTotal,
			Duration:         time.Since(start),
		}, nil
	}

	n, err := svc.uploadSingleFile(tctx, client, localPath, remotePath, info.Size(), createDirs, overwrite)
	if err != nil {
		return nil, err
	}
	return &TransferResult{
		Operation:        "upload",
		LocalPath:        localPath,
		RemotePath:       remotePath,
		BytesTransferred: n,
		FilesTransferred: 1,
		Duration:         time.Since(start),
	}, nil
}

func (svc *Service) uploadSingleFile(ctx context.Context, client *sftp.Client, localPath, remotePath string, size int64, createDirs, overwrite bool) (int64, error) {
	if svc.cfg.MaxFileSize > 0 && size > svc.cfg.MaxFileSize {
		return 0, fmt.Errorf("local file size (%d bytes) exceeds max_file_size (%d bytes)", size, svc.cfg.MaxFileSize)
	}

	if _, err := client.Stat(remotePath); err == nil && !overwrite {
		return 0, fmt.Errorf("remote file already exists: %s (set overwrite=true to replace)", remotePath)
	}

	if createDirs {
		dir := osadapter.DirRemotePath(remotePath)
		if dir != "" && dir != "." && dir != "/" {
			if err := client.MkdirAll(dir); err != nil {
				return 0, fmt.Errorf("mkdir remote %s: %w", dir, err)
			}
		}
	}

	lf, err := os.Open(localPath)
	if err != nil {
		return 0, fmt.Errorf("open local file: %w", err)
	}
	defer lf.Close()

	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	rf, err := client.OpenFile(remotePath, flags)
	if err != nil {
		return 0, fmt.Errorf("open remote file %s: %w", remotePath, err)
	}
	defer rf.Close()

	return copyWithContext(ctx, rf, lf)
}

func (svc *Service) uploadDir(ctx context.Context, client *sftp.Client, localRoot, remoteRoot string, overwrite bool) (int64, int, error) {
	var totalBytes int64
	var totalFiles int

	err := filepath.Walk(localRoot, func(curr string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(localRoot, curr)
		if err != nil {
			return err
		}
		relPosix := filepath.ToSlash(rel)
		target := remoteRoot
		if relPosix != "." {
			target = osadapter.JoinRemotePath(remoteRoot, relPosix)
		}
		if info.IsDir() {
			return client.MkdirAll(target)
		}
		n, err := svc.uploadSingleFile(ctx, client, curr, target, info.Size(), false, overwrite)
		if err != nil {
			return err
		}
		totalBytes += n
		totalFiles++
		return nil
	})
	return totalBytes, totalFiles, err
}

func (svc *Service) Download(ctx context.Context, sess *sshconn.Session, remotePath, localPath string, createDirs, overwrite bool) (*TransferResult, error) {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return nil, err
	}

	remotePath = osadapter.NormalizeRemotePath(remotePath)
	localPath = config.ExpandPath(localPath)

	info, err := client.Stat(remotePath)
	if err != nil {
		return nil, fmt.Errorf("stat remote path %s: %w", remotePath, err)
	}

	start := time.Now()
	if info.IsDir() {
		bytesTotal, filesTotal, err := svc.downloadDir(tctx, client, remotePath, localPath, overwrite)
		if err != nil {
			return nil, err
		}
		return &TransferResult{
			Operation:        "download",
			LocalPath:        localPath,
			RemotePath:       remotePath,
			BytesTransferred: bytesTotal,
			FilesTransferred: filesTotal,
			Duration:         time.Since(start),
		}, nil
	}

	n, err := svc.downloadSingleFile(tctx, client, remotePath, localPath, info.Size(), createDirs, overwrite)
	if err != nil {
		return nil, err
	}
	return &TransferResult{
		Operation:        "download",
		LocalPath:        localPath,
		RemotePath:       remotePath,
		BytesTransferred: n,
		FilesTransferred: 1,
		Duration:         time.Since(start),
	}, nil
}

func (svc *Service) downloadSingleFile(ctx context.Context, client *sftp.Client, remotePath, localPath string, size int64, createDirs, overwrite bool) (int64, error) {
	if svc.cfg.MaxFileSize > 0 && size > svc.cfg.MaxFileSize {
		return 0, fmt.Errorf("remote file size (%d bytes) exceeds max_file_size (%d bytes)", size, svc.cfg.MaxFileSize)
	}

	if _, err := os.Stat(localPath); err == nil && !overwrite {
		return 0, fmt.Errorf("local file already exists: %s (set overwrite=true to replace)", localPath)
	}

	if createDirs {
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			return 0, fmt.Errorf("mkdir local dir: %w", err)
		}
	}

	rf, err := client.Open(remotePath)
	if err != nil {
		return 0, fmt.Errorf("open remote file %s: %w", remotePath, err)
	}
	defer rf.Close()

	lf, err := os.OpenFile(localPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("open local file %s: %w", localPath, err)
	}
	defer lf.Close()

	return copyWithContext(ctx, lf, rf)
}

func (svc *Service) downloadDir(ctx context.Context, client *sftp.Client, remoteRoot, localRoot string, overwrite bool) (int64, int, error) {
	var totalBytes int64
	var totalFiles int

	walker := client.Walk(remoteRoot)
	for walker.Step() {
		if ctx.Err() != nil {
			return totalBytes, totalFiles, ctx.Err()
		}
		if err := walker.Err(); err != nil {
			return totalBytes, totalFiles, err
		}
		rpath := osadapter.NormalizeRemotePath(walker.Path())
		info := walker.Stat()

		rel := strings.TrimPrefix(rpath, remoteRoot)
		rel = strings.TrimPrefix(rel, "/")
		target := localRoot
		if rel != "" {
			target = filepath.Join(localRoot, filepath.FromSlash(rel))
		}
		if info.IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return totalBytes, totalFiles, err
			}
			continue
		}
		n, err := svc.downloadSingleFile(ctx, client, rpath, target, info.Size(), true, overwrite)
		if err != nil {
			return totalBytes, totalFiles, err
		}
		totalBytes += n
		totalFiles++
	}
	return totalBytes, totalFiles, nil
}

// ReadText reads a remote UTF-8 text file directly into memory with optional line slicing.
func (svc *Service) ReadText(ctx context.Context, sess *sshconn.Session, remotePath string, startLine, maxLines int, maxBytes int64) (*TextReadResult, error) {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return nil, err
	}

	remotePath = osadapter.NormalizeRemotePath(remotePath)
	info, err := client.Stat(remotePath)
	if err != nil {
		return nil, fmt.Errorf("stat remote file %s: %w", remotePath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", remotePath)
	}

	limit := maxBytes
	if limit <= 0 {
		limit = svc.cfg.MaxTextBytes
	}
	if limit <= 0 {
		limit = 2 * 1024 * 1024
	}

	rf, err := client.Open(remotePath)
	if err != nil {
		return nil, fmt.Errorf("open remote file %s: %w", remotePath, err)
	}
	defer rf.Close()

	var sb strings.Builder
	limitedReader := io.LimitReader(rf, limit+1)
	if _, err := copyWithContext(tctx, &sb, limitedReader); err != nil {
		return nil, err
	}

	raw := sb.String()
	truncated := int64(len(raw)) > limit
	if truncated {
		raw = raw[:limit]
	}

	lines := strings.Split(raw, "\n")
	totalLines := len(lines)
	if startLine <= 0 {
		startLine = 1
	}
	if startLine > totalLines {
		return &TextReadResult{
			RemotePath: remotePath,
			Content:    "",
			TotalLines: totalLines,
			StartLine:  startLine,
			EndLine:    startLine - 1,
			Truncated:  truncated,
			TotalBytes: info.Size(),
		}, nil
	}

	endLine := totalLines
	if maxLines > 0 && startLine+maxLines-1 < endLine {
		endLine = startLine + maxLines - 1
		truncated = true
	}

	selected := strings.Join(lines[startLine-1:endLine], "\n")
	return &TextReadResult{
		RemotePath: remotePath,
		Content:    selected,
		TotalLines: totalLines,
		StartLine:  startLine,
		EndLine:    endLine,
		Truncated:  truncated,
		TotalBytes: info.Size(),
	}, nil
}

// WriteText writes text content directly to a remote file, supporting atomic temp+rename writes.
func (svc *Service) WriteText(ctx context.Context, sess *sshconn.Session, remotePath, content string, createDirs, overwrite, atomic bool) (int64, error) {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return 0, err
	}

	remotePath = osadapter.NormalizeRemotePath(remotePath)
	if svc.cfg.MaxTextBytes > 0 && int64(len(content)) > svc.cfg.MaxTextBytes {
		return 0, fmt.Errorf("content size (%d bytes) exceeds max_text_bytes (%d bytes)", len(content), svc.cfg.MaxTextBytes)
	}

	if _, err := client.Stat(remotePath); err == nil && !overwrite {
		return 0, fmt.Errorf("remote file already exists: %s (set overwrite=true to replace)", remotePath)
	}

	if createDirs {
		dir := osadapter.DirRemotePath(remotePath)
		if dir != "" && dir != "." && dir != "/" {
			if err := client.MkdirAll(dir); err != nil {
				return 0, fmt.Errorf("mkdir remote %s: %w", dir, err)
			}
		}
	}

	writeTarget := remotePath
	if atomic {
		writeTarget = fmt.Sprintf("%s.carrox-tmp-%d", remotePath, time.Now().UnixNano())
	}

	rf, err := client.OpenFile(writeTarget, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return 0, fmt.Errorf("open remote file %s: %w", writeTarget, err)
	}

	n, copyErr := copyWithContext(tctx, rf, strings.NewReader(content))
	closeErr := rf.Close()
	if copyErr != nil {
		if atomic {
			_ = client.Remove(writeTarget)
		}
		return n, copyErr
	}
	if closeErr != nil {
		if atomic {
			_ = client.Remove(writeTarget)
		}
		return n, closeErr
	}

	if atomic {
		if err := client.PosixRename(writeTarget, remotePath); err != nil {
			// Fallback to standard Rename (e.g., Windows OpenSSH SFTP without posix-rename extension).
			_ = client.Remove(remotePath)
			if err2 := client.Rename(writeTarget, remotePath); err2 != nil {
				_ = client.Remove(writeTarget)
				return n, fmt.Errorf("atomic rename failed: %w", err2)
			}
		}
	}
	return n, nil
}

func (svc *Service) ListDir(ctx context.Context, sess *sshconn.Session, remotePath string, recursive bool, maxEntries int) ([]FileEntry, bool, error) {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return nil, false, err
	}

	remotePath = osadapter.NormalizeRemotePath(remotePath)
	if maxEntries <= 0 {
		maxEntries = 500
	}

	var entries []FileEntry
	truncated := false

	if !recursive {
		list, err := client.ReadDir(remotePath)
		if err != nil {
			return nil, false, fmt.Errorf("read remote dir %s: %w", remotePath, err)
		}
		for _, info := range list {
			if len(entries) >= maxEntries {
				truncated = true
				break
			}
			entries = append(entries, FileEntry{
				Name:     info.Name(),
				Path:     osadapter.JoinRemotePath(remotePath, info.Name()),
				Type:     fileType(info),
				Size:     info.Size(),
				Mode:     info.Mode().String(),
				Modified: info.ModTime(),
			})
		}
		return entries, truncated, nil
	}

	walker := client.Walk(remotePath)
	for walker.Step() {
		if tctx.Err() != nil {
			return entries, truncated, tctx.Err()
		}
		if err := walker.Err(); err != nil {
			return entries, truncated, err
		}
		p := osadapter.NormalizeRemotePath(walker.Path())
		if p == remotePath {
			continue
		}
		if len(entries) >= maxEntries {
			truncated = true
			break
		}
		info := walker.Stat()
		entries = append(entries, FileEntry{
			Name:     path.Base(p),
			Path:     p,
			Type:     fileType(info),
			Size:     info.Size(),
			Mode:     info.Mode().String(),
			Modified: info.ModTime(),
		})
	}
	return entries, truncated, nil
}

func (svc *Service) Mkdir(ctx context.Context, sess *sshconn.Session, remotePath string, recursive bool) error {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return err
	}
	remotePath = osadapter.NormalizeRemotePath(remotePath)
	if recursive {
		return client.MkdirAll(remotePath)
	}
	return client.Mkdir(remotePath)
}

func (svc *Service) Delete(ctx context.Context, sess *sshconn.Session, remotePath string, recursive bool) error {
	tctx, cancel := svc.withTimeout(ctx)
	defer cancel()

	client, err := sess.GetSFTP(tctx)
	if err != nil {
		return err
	}
	remotePath = osadapter.NormalizeRemotePath(remotePath)
	info, err := client.Stat(remotePath)
	if err != nil {
		return fmt.Errorf("stat remote path %s: %w", remotePath, err)
	}
	if info.IsDir() {
		if recursive {
			return client.RemoveAll(remotePath)
		}
		return client.RemoveDirectory(remotePath)
	}
	return client.Remove(remotePath)
}

func fileType(info os.FileInfo) string {
	if info.IsDir() {
		return "directory"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "symlink"
	}
	return "file"
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64*1024)
	var total int64
	for {
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		default:
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			if nw > 0 {
				total += int64(nw)
			}
			if werr != nil {
				return total, werr
			}
			if nr != nw {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return total, nil
			}
			return total, rerr
		}
	}
}
