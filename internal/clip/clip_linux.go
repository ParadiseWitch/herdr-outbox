//go:build !windows && !darwin

package clip

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"github.com/atotto/clipboard"
)

// pasteTool is the clipboard helper this desktop has: wl-paste on Wayland, xclip
// on X11. Both list the offered MIME types and can emit one of them verbatim,
// which is all the three shapes need.
type pasteTool struct {
	exe      string
	listArgs []string
	typeArgs []string // followed by the MIME type
}

func findPasteTool() (pasteTool, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if exe, err := exec.LookPath("wl-paste"); err == nil {
			return pasteTool{exe, []string{"--list-types"}, []string{"--no-newline", "--type"}}, nil
		}
	}
	if exe, err := exec.LookPath("xclip"); err == nil {
		return pasteTool{exe,
			[]string{"-selection", "clipboard", "-t", "TARGETS", "-o"},
			[]string{"-selection", "clipboard", "-t"}}, nil
	}
	return pasteTool{}, fmt.Errorf("wl-paste or xclip is required to paste files and images")
}

func (t pasteTool) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, t.exe, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("clipboard: %s", msg)
	}
	return stdout.Bytes(), nil
}

func readNative(ctx context.Context, imagePath string) ([]byte, error) {
	tool, err := findPasteTool()
	if err != nil {
		return nil, err
	}
	typesRaw, err := tool.run(ctx, tool.listArgs...)
	if err != nil {
		return nil, err
	}
	types := string(typesRaw)
	has := func(mime string) bool { return strings.Contains(types, mime) }

	switch {
	case has("text/uri-list"), has("x-special/gnome-copied-files"):
		mime := "text/uri-list"
		if !has(mime) {
			mime = "x-special/gnome-copied-files"
		}
		raw, err := tool.run(ctx, append(tool.typeArgs, mime)...)
		if err != nil {
			return nil, err
		}
		return []byte("FILES\n" + strings.Join(fileURIs(string(raw)), "\n")), nil
	case has("image/png"):
		data, err := tool.run(ctx, append(tool.typeArgs, "image/png")...)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(imagePath, data, 0o600); err != nil {
			return nil, err
		}
		return []byte("IMAGE\n"), nil
	default:
		// Text stays on the library the editor already used, so a desktop without
		// either helper pastes exactly as well as it did before.
		text, err := clipboard.ReadAll()
		if err != nil {
			return nil, err
		}
		if text == "" {
			return []byte("EMPTY\n"), nil
		}
		return []byte("TEXT\n" + text), nil
	}
}

// fileURIs turns a copied-file payload into paths. GNOME prefixes its list with a
// verb line ("copy" or "cut"), and a URI list may carry comments; both are dropped
// rather than pasted as if they were filenames.
func fileURIs(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "copy" || line == "cut" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, "file://") {
			out = append(out, line)
			continue
		}
		if u, err := url.Parse(line); err == nil {
			out = append(out, u.Path)
		}
	}
	return out
}
