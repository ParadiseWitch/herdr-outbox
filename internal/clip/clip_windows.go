//go:build windows

package clip

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"github.com/atotto/clipboard"
)

// Clipboard format ids from the Win32 headers. CF_HDROP is a file list copied
// from Explorer; the DIB and bitmap formats are what a screenshot or a copied
// picture lands in; "PNG" is a registered format some apps offer alongside them.
const (
	cfHDROP  = 15
	cfDIB    = 8
	cfDIBV5  = 17
	cfBITMAP = 2
)

var (
	user32                     = syscall.NewLazyDLL("user32.dll")
	procIsClipboardFormatAvail = user32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFmt   = user32.NewProc("RegisterClipboardFormatW")
)

func hasFormat(format uintptr) bool {
	r, _, _ := procIsClipboardFormatAvail.Call(format)
	return r != 0
}

func hasPNGFormat() bool {
	name, err := syscall.UTF16PtrFromString("PNG")
	if err != nil {
		return false
	}
	r, _, _ := procRegisterClipboardFmt.Call(uintptr(unsafe.Pointer(name)))
	return r != 0 && hasFormat(r)
}

// readNative keeps plain text on the fast path and only pays for a subprocess
// when the clipboard actually holds files or a picture.
//
// Text is read through the Win32 API directly, which costs microseconds. Asking
// PowerShell for it would add half a second to the most common paste there is, so
// the format is checked first and PowerShell is started only for the two formats
// Go cannot decode on its own.
func readNative(ctx context.Context, imagePath string) ([]byte, error) {
	if !hasFormat(cfHDROP) && !hasFormat(cfDIB) && !hasFormat(cfDIBV5) &&
		!hasFormat(cfBITMAP) && !hasPNGFormat() {
		text, err := clipboard.ReadAll()
		if err != nil {
			return nil, err
		}
		if text == "" {
			return []byte("EMPTY\n"), nil
		}
		return []byte("TEXT\n" + text), nil
	}
	return runPowerShell(ctx, imagePath)
}

// powerShellScript answers with the kind protocol parse understands. STA matters:
// the OLE clipboard refuses to open from a multithreaded apartment, which is the
// default for pwsh, so the runner asks for -STA explicitly.
//
// The console is switched to UTF-8 before anything is printed, because a path with
// Chinese characters would otherwise arrive as the machine's ANSI code page and
// name a file that does not exist.
const powerShellScript = `$ErrorActionPreference='Stop'
[Console]::OutputEncoding=[Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
if ([Windows.Forms.Clipboard]::ContainsFileDropList()) {
  [Console]::Out.WriteLine('FILES')
  foreach ($f in [Windows.Forms.Clipboard]::GetFileDropList()) { [Console]::Out.WriteLine($f) }
} elseif ([Windows.Forms.Clipboard]::ContainsData('PNG')) {
  $s = [Windows.Forms.Clipboard]::GetData('PNG')
  $b = New-Object byte[] $s.Length
  [void]$s.Read($b, 0, $s.Length)
  [IO.File]::WriteAllBytes(%s, $b)
  [Console]::Out.WriteLine('IMAGE')
} elseif ([Windows.Forms.Clipboard]::ContainsImage()) {
  $i = [Windows.Forms.Clipboard]::GetImage()
  $i.Save(%s, [Drawing.Imaging.ImageFormat]::Png)
  $i.Dispose()
  [Console]::Out.WriteLine('IMAGE')
} elseif ([Windows.Forms.Clipboard]::ContainsText()) {
  [Console]::Out.WriteLine('TEXT')
  [Console]::Out.Write([Windows.Forms.Clipboard]::GetText())
} else {
  [Console]::Out.WriteLine('EMPTY')
}`

func runPowerShell(ctx context.Context, imagePath string) ([]byte, error) {
	exe, err := exec.LookPath("powershell.exe")
	if err != nil {
		// PowerShell 7 is not a substitute: it has no -STA switch, and the OLE
		// clipboard calls above fail from its default apartment.
		return nil, fmt.Errorf("powershell.exe is required to paste files and images: %w", err)
	}
	literal := quoteSingle(imagePath)
	script := fmt.Sprintf(powerShellScript, literal, literal)
	cmd := exec.CommandContext(ctx, exe,
		"-NoProfile", "-NonInteractive", "-STA", "-ExecutionPolicy", "Bypass", "-Command", script)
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
