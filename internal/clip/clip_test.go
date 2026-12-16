package clip

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pngBytes is the smallest thing that still passes the signature check, so a test
// about the protocol does not depend on a real screenshot.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), []byte("rest-of-image")...)

func writeImage(t *testing.T, dir string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, "clipboard.png")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The helpers answer over a text console, so the payload arrives with the
// platform's line endings and sometimes a byte-order mark. A path that keeps its
// carriage return names a file that does not exist.
func TestParseNormalisesHelperOutput(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name  string
		out   string
		want  Payload
		image []byte
	}{
		{
			name: "files with CRLF",
			out:  "FILES\r\nD:\\a\\one.png\r\nD:\\a\\two.md\r\n",
			want: Payload{Files: []string{`D:\a\one.png`, `D:\a\two.md`}},
		},
		{
			name: "files with a byte-order mark",
			out:  "\ufeffFILES\n/tmp/one.png\n",
			want: Payload{Files: []string{"/tmp/one.png"}},
		},
		{
			name: "text keeps its own blank lines",
			out:  "TEXT\n第一行\n\n第三行\n",
			want: Payload{Text: "第一行\n\n第三行\n"},
		},
		{
			name: "text with no trailing newline",
			out:  "TEXT\n裸文本",
			want: Payload{Text: "裸文本"},
		},
		{
			name:  "image",
			out:   "IMAGE\n",
			want:  Payload{Image: pngBytes},
			image: pngBytes,
		},
		{name: "empty", out: "EMPTY\n", want: Payload{}},
		{name: "no output at all", out: "", want: Payload{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "clipboard.png")
			if tc.image != nil {
				path = writeImage(t, dir, tc.image)
			}
			got, err := parse([]byte(tc.out), path)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got.Text != tc.want.Text {
				t.Fatalf("text = %q, want %q", got.Text, tc.want.Text)
			}
			if strings.Join(got.Files, "|") != strings.Join(tc.want.Files, "|") {
				t.Fatalf("files = %v, want %v", got.Files, tc.want.Files)
			}
			if string(got.Image) != string(tc.want.Image) {
				t.Fatalf("image = %d bytes, want %d", len(got.Image), len(tc.want.Image))
			}
		})
	}
}

// A helper that claims an image but writes something else must not have its bytes
// stored as a .png the agent then fails to open.
func TestParseRejectsNonPNGImage(t *testing.T) {
	dir := t.TempDir()
	path := writeImage(t, dir, []byte("GIF89a not a png"))
	if _, err := parse([]byte("IMAGE\n"), path); err == nil {
		t.Fatal("a non-PNG payload was accepted as an image")
	}
	if _, err := parse([]byte("IMAGE\n"), filepath.Join(dir, "missing.png")); err == nil {
		t.Fatal("a missing image file was accepted")
	}
}

// An unrecognised answer is an error, not silence: swallowing it would look to the
// user like an empty clipboard when the helper actually broke.
func TestParseRejectsUnknownKind(t *testing.T) {
	if _, err := parse([]byte("WAT\nsomething"), filepath.Join(t.TempDir(), "x.png")); err == nil {
		t.Fatal("an unknown kind was accepted")
	}
}

func TestEmptyPayload(t *testing.T) {
	if !(Payload{}).Empty() {
		t.Fatal("zero payload is not empty")
	}
	for _, p := range []Payload{{Text: "x"}, {Files: []string{"x"}}, {Image: pngBytes}} {
		if p.Empty() {
			t.Fatalf("payload %+v reported empty", p)
		}
	}
}

// A path with an apostrophe must survive being embedded in the helper's script,
// or the script breaks on a file the user is allowed to have.
func TestQuoteSingleEscapes(t *testing.T) {
	if got := quoteSingle(`C:\it's\a.png`); got != `'C:\it''s\a.png'` {
		t.Fatalf("quoted = %s", got)
	}
}
