// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// Images the owner attaches to a message (D70). They are the owner's input,
// like their text. Each is decoded and encoded again with the standard
// library before anything else sees it: that drops metadata (a phone photo's
// EXIF can carry where it was taken) and proves the file is the image it
// claims to be. Formats the standard library can't encode again (WebP, HEIC)
// are refused rather than passed through as they are.
const (
	maxImages      = 4
	maxImageIn     = 12 << 20   // bytes read per uploaded file
	maxImageOut    = 3_750_000  // after encoding: under the API's 5 MB per image once base64
	maxImagePixels = 12_500_000 // a 12 MP phone photo fits; decoding takes 4 bytes a pixel
	maxPromptBody  = 4*maxImageIn + 1<<20
)

type upload struct {
	MIME string
	Data []byte
	Name string // stored as, under the session's images/
}

var imageNameRe = regexp.MustCompile(`^[0-9a-f]{16}\.(png|jpg)$`)

// One upload decodes at a time: memory stays bounded by one image.
var decodeMu sync.Mutex

func processImages(files []*multipart.FileHeader) ([]upload, error) {
	if len(files) > maxImages {
		return nil, fmt.Errorf("at most %d images a message", maxImages)
	}
	decodeMu.Lock()
	defer decodeMu.Unlock()
	var out []upload
	for _, fh := range files {
		u, err := processImage(fh)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fh.Filename, err)
		}
		out = append(out, u)
	}
	return out, nil
}

func processImage(fh *multipart.FileHeader) (upload, error) {
	f, err := fh.Open()
	if err != nil {
		return upload{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxImageIn+1))
	if err != nil {
		return upload{}, err
	}
	if len(raw) > maxImageIn {
		return upload{}, fmt.Errorf("over %d MB", maxImageIn>>20)
	}
	switch http.DetectContentType(raw) {
	case "image/png", "image/jpeg", "image/gif":
	default:
		return upload{}, errors.New("only PNG, JPEG or GIF (WebP and HEIC can't be cleaned here; take a screenshot or export as JPEG)")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return upload{}, errors.New("not a readable image")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 10000 || cfg.Height > 10000 || cfg.Width*cfg.Height > maxImagePixels {
		return upload{}, fmt.Errorf("%dx%d is too large; crop or shrink it", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return upload{}, errors.New("not a readable image")
	}
	var buf bytes.Buffer
	mime, ext := "image/png", "png"
	switch format {
	case "jpeg":
		mime, ext = "image/jpeg", "jpg"
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88})
	default: // png, and gif (its first frame) as png
		err = png.Encode(&buf, img)
	}
	if err != nil {
		return upload{}, err
	}
	if buf.Len() > maxImageOut { // a big photo saved as PNG, or a large JPEG: try a smaller JPEG
		buf.Reset()
		mime, ext = "image/jpeg", "jpg"
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
			return upload{}, err
		}
		if buf.Len() > maxImageOut {
			return upload{}, errors.New("too large even as a JPEG; crop it")
		}
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return upload{MIME: mime, Data: buf.Bytes(), Name: hex.EncodeToString(b) + "." + ext}, nil
}

// saveImages keeps a message's images with the session's transcript (90
// days, like the transcript; never in git or backups).
func (s *store) saveImages(id string, ups []upload) error {
	dir := filepath.Join(s.dir, "sessions", id, "images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, u := range ups {
		if err := os.WriteFile(filepath.Join(dir, u.Name), u.Data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) image(id, name string) ([]byte, error) {
	if !idRe.MatchString(id) || !imageNameRe.MatchString(name) {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(filepath.Join(s.dir, "sessions", id, "images", name))
}

// gif is imported for its decoder (image.Decode finds it by registration).
var _ = gif.Decode
