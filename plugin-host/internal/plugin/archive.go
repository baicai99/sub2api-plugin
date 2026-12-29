package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	maxArchiveBytes      = 32 << 20                // 32 MiB
	maxTarStreamBytes    = maxArchiveBytes + 4<<20 // 36 MiB decompressed tar stream ceiling (data + headers)
	maxArchiveFiles      = 500
	maxSingleFile        = 16 << 20 // 16 MiB
	maxChecksumFileBytes = 64 << 20 // 64 MiB per-file ceiling for checksum streaming
)

// extractPackageFromPath extracts a directory, .tar.gz/.tgz, or .zip into dstDir.
// It uses os.Lstat to reject symlinks and non-regular files at the root.
func extractPackageFromPath(srcPath, dstDir string) error {
	info, err := os.Lstat(srcPath)
	if err != nil {
		return fmt.Errorf("stat source %q: %w", srcPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("symlinks are not permitted as plugin source")
	}
	if info.IsDir() {
		return copyDirSafe(srcPath, dstDir)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("non-regular file is not permitted as plugin source")
	}
	data, err := readLimitedFile(srcPath, maxArchiveBytes)
	if err != nil {
		return err
	}
	return extractArchiveBytes(data, dstDir)
}

func extractArchiveBytes(data []byte, dstDir string) error {
	if len(data) == 0 {
		return fmt.Errorf("empty archive payload")
	}
	if len(data) > maxArchiveBytes {
		return fmt.Errorf("%w: archive exceeds max size (%d bytes)", ErrArchiveTooLarge, maxArchiveBytes)
	}

	tmpDir, err := os.MkdirTemp("", "s2p-extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	switch {
	case len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b:
		if err := extractTarGz(data, tmpDir); err != nil {
			return err
		}
	case len(data) >= 4 && bytes.Equal(data[:4], []byte{'P', 'K', 0x03, 0x04}):
		if err := extractZip(data, tmpDir); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported archive format (expected .tar.gz or .zip)")
	}

	rootDir, err := locatePluginRoot(tmpDir)
	if err != nil {
		return err
	}
	return copyDirSafe(rootDir, dstDir)
}

func locatePluginRoot(dir string) (string, error) {
	if fi, err := os.Lstat(filepath.Join(dir, "plugin.json")); err == nil && fi.Mode().IsRegular() {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var dirs []string
	for _, e := range entries {
		name := e.Name()
		if name == "__MACOSX" || strings.HasPrefix(name, ".") {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(dir, name))
		}
	}
	if len(dirs) == 1 {
		if fi, err := os.Lstat(filepath.Join(dirs[0], "plugin.json")); err == nil && fi.Mode().IsRegular() {
			return dirs[0], nil
		}
	}
	return "", fmt.Errorf("plugin.json not found in package root")
}

type limitedStreamReader struct {
	r        io.Reader
	maxBytes int64
	read     int64
	exceeded bool
}

func (l *limitedStreamReader) Read(p []byte) (int, error) {
	rem := l.maxBytes - l.read
	if rem <= 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			l.exceeded = true
			return 0, fmt.Errorf("%w: decompressed tar stream exceeds max size (%d bytes)", ErrArchiveTooLarge, l.maxBytes)
		}
		if err == nil {
			return 0, nil
		}
		return 0, err
	}
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)
	return n, err
}

func extractTarGz(data []byte, dstDir string) error {
	return extractTarGzWithLimits(data, dstDir, maxArchiveBytes, maxTarStreamBytes, maxArchiveFiles, maxSingleFile)
}

func extractTarGzWithLimits(data []byte, dstDir string, maxBytes, maxStreamBytes int64, maxFiles int, maxSingle int64) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	limited := &limitedStreamReader{r: gz, maxBytes: maxStreamBytes}
	tr := tar.NewReader(limited)
	fileCount := 0
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if limited.exceeded || errors.Is(err, ErrArchiveTooLarge) {
				return fmt.Errorf("%w: decompressed tar stream exceeds max size", ErrArchiveTooLarge)
			}
			return fmt.Errorf("read tar entry: %w", err)
		}
		fileCount++
		if fileCount > maxFiles {
			return fmt.Errorf("archive exceeds max file count (%d)", maxFiles)
		}

		target, err := safeJoin(dstDir, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxSingle {
				return fmt.Errorf("file %q exceeds max single file size", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			remaining := maxBytes - totalBytes
			readLimit := maxSingle
			if remaining < readLimit {
				readLimit = remaining
			}
			n, copyErr := io.Copy(f, io.LimitReader(tr, readLimit+1))
			closeErr := f.Close()
			if copyErr != nil {
				if limited.exceeded || errors.Is(copyErr, ErrArchiveTooLarge) {
					return fmt.Errorf("%w: decompressed tar stream exceeds max size", ErrArchiveTooLarge)
				}
				return copyErr
			}
			if n > maxSingle {
				return fmt.Errorf("file %q exceeds max single file size", hdr.Name)
			}
			totalBytes += n
			if totalBytes > maxBytes {
				return fmt.Errorf("%w: extracted archive exceeds max total size", ErrArchiveTooLarge)
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeXHeader, tar.TypeXGlobalHeader:
			// PAX metadata headers carry no extractable filesystem entry.
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("symlinks are not permitted in plugin packages (%q)", hdr.Name)
		default:
			return fmt.Errorf("unsupported tar entry type %q in plugin package (%q)", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func extractZip(data []byte, dstDir string) error {
	return extractZipWithLimits(data, dstDir, maxArchiveBytes, maxArchiveFiles, maxSingleFile)
}

func extractZipWithLimits(data []byte, dstDir string, maxBytes int64, maxFiles int, maxSingle int64) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("open zip archive: %w", err)
	}
	if len(zr.File) > maxFiles {
		return fmt.Errorf("archive exceeds max file count (%d)", maxFiles)
	}
	var totalBytes int64
	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not permitted in plugin packages (%q)", zf.Name)
		}
		target, err := safeJoin(dstDir, zf.Name)
		if err != nil {
			return err
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if zf.UncompressedSize64 > uint64(maxSingle) {
			return fmt.Errorf("file %q exceeds max single file size", zf.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		remaining := maxBytes - totalBytes
		readLimit := maxSingle
		if remaining < readLimit {
			readLimit = remaining
		}
		n, copyErr := io.Copy(f, io.LimitReader(rc, readLimit+1))
		closeErr := f.Close()
		rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if n > maxSingle {
			return fmt.Errorf("file %q exceeds max single file size", zf.Name)
		}
		totalBytes += n
		if totalBytes > maxBytes {
			return fmt.Errorf("%w: extracted archive exceeds max total size", ErrArchiveTooLarge)
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func copyDirSafe(srcDir, dstDir string) error {
	return copyDirSafeWithLimits(srcDir, dstDir, maxArchiveBytes, maxArchiveFiles, maxSingleFile)
}

func copyDirSafeWithLimits(srcDir, dstDir string, maxTotalBytes int64, maxFiles int, maxSingle int64) error {
	srcAbs, err := filepath.Abs(srcDir)
	if err != nil {
		return err
	}
	rootInfo, err := os.Lstat(srcAbs)
	if err != nil {
		return err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return fmt.Errorf("plugin source root must be a real directory")
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	fileCount := 0
	var totalBytes int64
	return filepath.WalkDir(srcAbs, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcAbs, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not permitted in plugin packages (%q)", rel)
		}
		target, err := safeJoin(dstDir, rel)
		if err != nil {
			return err
		}
		fileCount++
		if fileCount > maxFiles {
			return fmt.Errorf("plugin exceeds max file count (%d)", maxFiles)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular file is not permitted in plugin packages (%q)", rel)
		}
		remaining := maxTotalBytes - totalBytes
		if remaining <= 0 {
			return fmt.Errorf("%w: copied bytes exceed limit", ErrArchiveTooLarge)
		}
		readLimit := maxSingle
		if remaining < readLimit {
			readLimit = remaining
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, _, err := openRegularNoFollow(p)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = in.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(in, readLimit+1))
		closeOutErr := out.Close()
		closeInErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeOutErr != nil {
			return closeOutErr
		}
		if closeInErr != nil {
			return closeInErr
		}
		if n > maxSingle {
			return fmt.Errorf("%w: file %q exceeds max single file size", ErrArchiveTooLarge, rel)
		}
		totalBytes += n
		if totalBytes > maxTotalBytes {
			return fmt.Errorf("%w: copied bytes exceed limit", ErrArchiveTooLarge)
		}
		return nil
	})
}

func computeDirChecksum(dir string) (string, error) {
	return computeDirChecksumWithLimit(dir, maxChecksumFileBytes)
}

func computeDirChecksumWithLimit(dir string, maxFileBytes int64) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not permitted in plugin directory (%q)", filepath.ToSlash(rel))
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular file is not permitted in plugin directory (%q)", filepath.ToSlash(rel))
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		h.Write([]byte(rel))
		h.Write([]byte{0})
		fullPath := filepath.Join(dir, filepath.FromSlash(rel))
		f, _, err := openRegularNoFollow(fullPath)
		if err != nil {
			return "", fmt.Errorf("open %q for checksum: %w", rel, err)
		}
		n, copyErr := io.CopyN(h, f, maxFileBytes+1)
		closeErr := f.Close()
		if copyErr != nil && !errors.Is(copyErr, io.EOF) {
			return "", fmt.Errorf("read %q for checksum: %w", rel, copyErr)
		}
		if closeErr != nil {
			return "", fmt.Errorf("close %q after checksum: %w", rel, closeErr)
		}
		if n > maxFileBytes {
			return "", fmt.Errorf("%w: file %q exceeds max checksum size (%d bytes)", ErrArchiveTooLarge, rel, maxFileBytes)
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func safeJoin(baseDir, relPath string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(relPath, "\\", "/")))
	if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path traversal rejected: %q", relPath)
	}
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(baseAbs, cleaned)
	if full != baseAbs && !strings.HasPrefix(full, baseAbs+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes destination: %q", relPath)
	}
	return full, nil
}

// openRegularNoFollow opens a regular file without following leaf symlinks or blocking on FIFOs.
func openRegularNoFollow(p string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("non-regular file is not permitted")
	}
	return f, fi, nil
}

func readLimitedFile(p string, maxBytes int64) ([]byte, error) {
	f, _, err := openRegularNoFollow(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: file exceeds max size (%d bytes)", ErrArchiveTooLarge, maxBytes)
	}
	return data, nil
}
