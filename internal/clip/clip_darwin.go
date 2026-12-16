//go:build darwin

package clip

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// macOS is read through NSPasteboard from JavaScript for Automation, in one
// subprocess. AppleScript would need a different incantation per format and can
// only name one file at a time; the pasteboard API answers all three shapes and
// every copied file in one pass.
//
// The script's last expression is its answer: osascript prints that to stdout,
// while console.log in JXA goes to stderr, which is why the lines are joined and
// returned rather than logged.
const jxaScript = `ObjC.import('AppKit');
const pb = $.NSPasteboard.generalPasteboard;
const types = ObjC.unwrap(pb.types).map(function (t) { return ObjC.unwrap(t); });
const lines = [];
if (types.indexOf('public.file-url') !== -1) {
  lines.push('FILES');
  const items = ObjC.unwrap(pb.pasteboardItems);
  for (const item of items) {
    const s = item.stringForType($('public.file-url'));
    if (s) {
      const u = $.NSURL.URLWithString(s);
      lines.push(ObjC.unwrap(u.path));
    }
  }
} else if (types.indexOf('public.png') !== -1 || types.indexOf('public.tiff') !== -1) {
  let data = pb.dataForType($('public.png'));
  if (!data || data.isNil()) {
    const rep = $.NSBitmapImageRep.imageRepWithData(pb.dataForType($('public.tiff')));
    data = rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $());
  }
  data.writeToFileAtomically($(%s), true);
  lines.push('IMAGE');
} else {
  const s = pb.stringForType($('public.utf8-plain-text'));
  if (s && !s.isNil()) {
    lines.push('TEXT');
    lines.push(ObjC.unwrap(s));
  } else {
    lines.push('EMPTY');
  }
}
lines.join('\n');`

func readNative(ctx context.Context, imagePath string) ([]byte, error) {
	exe, err := exec.LookPath("osascript")
	if err != nil {
		return nil, fmt.Errorf("osascript is required to paste files and images: %w", err)
	}
	script := fmt.Sprintf(jxaScript, quoteSingle(imagePath))
	cmd := exec.CommandContext(ctx, exe, "-l", "JavaScript", "-e", script)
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
