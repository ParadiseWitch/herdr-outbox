// Package clip reads the system clipboard in the three shapes a message editor
// needs: text, a list of files, and an image.
//
// The outbox sends text to an agent, so an image cannot travel in the message
// itself. What travels is a path the agent can open: Read hands back the image
// bytes and the caller decides where to put them. Files are handed back as the
// paths they already have, never copied — a file the user copied in their file
// manager is already on disk and belongs to them.
package clip

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/atotto/clipboard"
)

// Payload is one read of the clipboard. At most one field is populated: the
// formats are mutually exclusive in practice, and the order they are preferred in
// is files, then image, then text — a copied file also offers its name as text,
// and pasting the name when the user meant the file would be the wrong answer.
type Payload struct {
	Text  string
	Files []string
	// Image holds PNG bytes, whatever raster format the platform offered.
	Image []byte
}

// Empty reports a clipboard with nothing this editor can insert.
func (p Payload) Empty() bool {
	return p.Text == "" && len(p.Files) == 0 && len(p.Image) == 0
}

// readTimeout bounds a clipboard read. The platform helpers are subprocesses
// (PowerShell, osascript, xclip) and one of them hanging must not wedge the editor.
const readTimeout = 10 * time.Second

// Read returns what the clipboard holds right now.
//
// A platform helper that is missing or fails is not an error the user should see:
// text pasting worked before this package existed, so Read falls back to plain
// text rather than turning every paste into a failure on an unusual desktop.
func Read(ctx context.Context) (Payload, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	dir, err := os.MkdirTemp("", "herdr-outbox-clip-")
	if err != nil {
		return Payload{}, err
	}
	defer os.RemoveAll(dir)
	imagePath := filepath.Join(dir, "clipboard.png")

	out, err := readNative(ctx, imagePath)
	if err != nil {
		if text, terr := clipboard.ReadAll(); terr == nil && text != "" {
			return Payload{Text: text}, nil
		}
		return Payload{}, err
	}
	return parse(out, imagePath)
}

// The helpers answer with a one-word kind on the first line. Files follow one per
// line; an image is written to the path they were given, because piping binary
// through a text console mangles it on Windows; text follows verbatim, with no
// trailing newline added, so a body that ends in a blank line survives the trip.
func parse(out []byte, imagePath string) (Payload, error) {
	s := strings.TrimPrefix(string(out), "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	kind, rest, _ := strings.Cut(s, "\n")
	switch strings.TrimSpace(kind) {
	case "FILES":
		var files []string
		for _, line := range strings.Split(rest, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				files = append(files, line)
			}
		}
		return Payload{Files: files}, nil
	case "IMAGE":
		data, err := os.ReadFile(imagePath)
		if err != nil {
			return Payload{}, fmt.Errorf("clipboard image: %w", err)
		}
		if !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
			return Payload{}, fmt.Errorf("clipboard image is not a PNG (%d bytes)", len(data))
		}
		return Payload{Image: data}, nil
	case "TEXT":
		return Payload{Text: rest}, nil
	case "EMPTY", "":
		return Payload{}, nil
	default:
		return Payload{}, fmt.Errorf("clipboard helper said %q", strings.TrimSpace(kind))
	}
}

// quoteSingle renders a path for a single-quoted PowerShell or shell literal.
func quoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
