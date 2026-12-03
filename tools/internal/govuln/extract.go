// SPDX-License-Identifier: Apache-2.0

// Package govuln finds the Go binaries in an image's layers and reads
// govulncheck's results for them (design §6.1, D27 step 3). Standard library
// only; govulncheck itself runs as a separate program.
package govuln

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Binary is a Go binary found in an image, copied to File.
type Binary struct {
	Path string // in the image, e.g. /usr/local/bin/traefik
	File string // the copy on disk
}

// ErrUnsupportedLayer means a layer's compression can't be read (zstd).
var ErrUnsupportedLayer = errors.New("unsupported layer compression")

// MinBinary is the smallest file considered: a Go binary is megabytes.
const MinBinary = 512 << 10

// Extract applies layers in order (bottom first) and copies every executable
// Go binary present in the final filesystem into dir. open returns a layer's
// stream (still compressed) and its media type; each stream is read to its
// end, so a digest-checking reader always gets to check. Files over maxSize
// are skipped.
func Extract(n int, open func(i int) (io.ReadCloser, string, error), dir string, maxSize int64) ([]Binary, error) {
	found := map[string]string{} // image path -> file on disk
	seq := 0
	drop := func(p string) {
		if f, ok := found[p]; ok {
			os.Remove(f)
			delete(found, p)
		}
	}
	dropUnder := func(d string) {
		for p := range found {
			if strings.HasPrefix(p, d+"/") {
				drop(p)
			}
		}
	}
	for i := range n {
		rc, mt, err := open(i)
		if err != nil {
			return nil, err
		}
		err = func() error {
			defer rc.Close()
			var r io.Reader = rc
			switch {
			case strings.Contains(mt, "zstd"):
				return fmt.Errorf("layer %d (%s): %w", i, mt, ErrUnsupportedLayer)
			case strings.Contains(mt, "gzip"):
				zr, err := gzip.NewReader(bufio.NewReader(rc))
				if err != nil {
					return fmt.Errorf("layer %d: %w", i, err)
				}
				r = zr
			}
			tr := tar.NewReader(r)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					return fmt.Errorf("layer %d: %w", i, err)
				}
				p := path.Clean("/" + h.Name)
				dirName, base := path.Split(p)
				dirName = strings.TrimSuffix(dirName, "/")
				switch {
				case base == ".wh..wh..opq":
					dropUnder(dirName)
					continue
				case strings.HasPrefix(base, ".wh."):
					gone := path.Join(dirName, strings.TrimPrefix(base, ".wh."))
					drop(gone)
					dropUnder(gone)
					continue
				}
				// Anything written at a path replaces what was there.
				drop(p)
				if h.Typeflag != tar.TypeReg || h.Mode&0o111 == 0 || h.Size < MinBinary || h.Size > maxSize {
					continue
				}
				var magic [4]byte
				if _, err := io.ReadFull(tr, magic[:]); err != nil {
					return fmt.Errorf("layer %d: %s: %w", i, p, err)
				}
				if string(magic[:]) != "\x7fELF" {
					continue
				}
				seq++
				f := filepath.Join(dir, fmt.Sprintf("bin-%d", seq))
				if err := writeFile(f, magic[:], tr); err != nil {
					return err
				}
				if _, err := buildinfo.ReadFile(f); err != nil {
					os.Remove(f) // ELF, not Go
					continue
				}
				found[p] = f
			}
			// Read the rest of the stream: the tar end blocks, gzip's
			// trailer, and the bytes the digest is checked over.
			if _, err := io.Copy(io.Discard, r); err != nil {
				return fmt.Errorf("layer %d: %w", i, err)
			}
			if _, err := io.Copy(io.Discard, rc); err != nil {
				return fmt.Errorf("layer %d: %w", i, err)
			}
			return nil
		}()
		if err != nil {
			for p := range found {
				drop(p)
			}
			return nil, err
		}
	}
	out := make([]Binary, 0, len(found))
	for p, f := range found {
		out = append(out, Binary{Path: p, File: f})
	}
	return out, nil
}

func writeFile(name string, head []byte, rest io.Reader) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(head); err != nil {
		f.Close()
		return err
	}
	if _, err := io.Copy(f, rest); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
