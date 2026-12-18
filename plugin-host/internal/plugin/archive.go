package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxArchiveBytes = 32 << 20 // 32 MiB
	maxArchiveFiles = 500
	maxSingleFile   = 16 << 20 // 16 MiB
)

// extractPackageToDir extracts a directory, .tar.gz/.tgz, or .zip into dstDir.
// It unwraps a single top-level folder if plugin.json is nested one level down.
func extractPackageFromPath(srcPath, dstDir string) error {
	info, err := os.Stat(srcPath)
	if err != nil {
		return fmt.Errorf("stat source %q: %w", srcPath, err)
	}
	if info.IsDir() {
		return copyDirSafe(srcPath, dstDir)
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
		return fmt.Errorf("archive exceeds max size (%d bytes)", maxArchiveBytes)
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
	if _, err := os.Stat(filepath.Join(dir, "plugin.json")); err == nil {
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
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(dir, name))
		}
	}
	if len(dirs) == 1 {
		if _, err := os.Stat(filepath.Join(dirs[0], "plugin.json")); err == nil {
			return dirs[0], nil
		}
	}
	return "", fmt.Errorf("plugin.json not found in package root")
}

func extractTarGz(data []byte, dstDir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	fileCount := 0
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		fileCount++
		if fileCount > maxArchiveFiles {
			return fmt.Errorf("archive exceeds max file count (%d)", maxArchiveFiles)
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
			if hdr.Size < 0 || hdr.Size > maxSingleFile {
				return fmt.Errorf("file %q exceeds max single file size", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			remaining := maxArchiveBytes - totalBytes
			readLimit := int64(maxSingleFile)
			if remaining < readLimit {
				readLimit = remaining
			}
			n, copyErr := io.Copy(f, io.LimitReader(tr, readLimit+1))
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if n > maxSingleFile {
				return fmt.Errorf("file %q exceeds max single file size", hdr.Name)
			}
			totalBytes += n
			if totalBytes > maxArchiveBytes {
				return fmt.Errorf("extracted archive exceeds max total size")
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("symlinks are not permitted in plugin packages (%q)", hdr.Name)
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
			return fmt.Errorf("extracted archive exceeds max total size")
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func copyDirSafe(srcDir, dstDir string) error {
	srcAbs, err := filepath.Abs(srcDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	fileCount := 0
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
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		fileCount++
		if fileCount > maxArchiveFiles {
			return fmt.Errorf("plugin exceeds max file count (%d)", maxArchiveFiles)
		}
		data, err := readLimitedFile(p, maxSingleFile)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func computeDirChecksum(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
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
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h.Write(b)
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

func readLimitedFile(p string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds max size (%d bytes)", p, maxBytes)
	}
	return data, nil
}
