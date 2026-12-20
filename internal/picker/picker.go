// Package picker opens the operating system's native media pickers.
package picker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrCancelled means the user closed the picker without choosing.
var ErrCancelled = errors.New("picker cancelled")

// PickFiles opens the platform's native media picker. source is "files"
// (Finder, Explorer or a desktop dialog) or "photos" (the selection in Apple
// Photos, macOS only).
func PickFiles(ctx context.Context, source string) ([]string, error) {
	if source == "photos" {
		if runtime.GOOS != "darwin" {
			return nil, errors.New("Apple Photos is only available on macOS")
		}
		return pickPhotosDarwin(ctx)
	}
	switch runtime.GOOS {
	case "darwin":
		return pickDarwin(ctx)
	case "windows":
		return pickWindows(ctx)
	default:
		return pickLinux(ctx)
	}
}

func pickDarwin(ctx context.Context) ([]string, error) {
	const script = `set theFiles to choose file with prompt "Select images or videos to geolocate" with multiple selections allowed
set out to ""
repeat with f in theFiles
	set out to out & POSIX path of f & linefeed
end repeat
return out`
	out, err := runOsa(ctx, script)
	if err != nil {
		if isPickerCancel(err) {
			return nil, ErrCancelled
		}
		return nil, fmt.Errorf("Finder picker failed: %w", err)
	}
	paths := nonEmptyLines(out)
	if len(paths) == 0 {
		return nil, ErrCancelled
	}
	return paths, nil
}

func pickPhotosDarwin(ctx context.Context) ([]string, error) {
	dir, err := os.MkdirTemp("", "geohunt-photos-*")
	if err != nil {
		return nil, err
	}
	// Open Photos and let the user choose there, instead of silently
	// exporting whatever happened to be highlighted before.
	const chooseScript = `tell application "Photos"
	activate
	repeat
		display dialog "Select one or more photos in Photos, then click Continue." buttons {"Cancel", "Continue"} default button "Continue" with title "geohunt"
		if (count of selection) > 0 then return "READY"
		display dialog "Nothing is selected yet. Pick photos in the Photos window, then try again." buttons {"Cancel", "Try again"} default button "Try again" with title "geohunt"
	end repeat
end tell`
	if out, err := runOsa(ctx, chooseScript); err != nil {
		os.RemoveAll(dir)
		if isPickerCancel(err) {
			return nil, ErrCancelled
		}
		return nil, fmt.Errorf("could not open Photos: %w", err)
	} else if strings.TrimSpace(out) != "READY" {
		os.RemoveAll(dir)
		return nil, ErrCancelled
	}
	exports := []string{
		fmt.Sprintf(`export sel to (POSIX file "%s") with using originals`, dir),
		fmt.Sprintf(`export sel to (POSIX file "%s" as alias) with using originals`, dir),
	}
	var lastErr error
	for _, export := range exports {
		script := `tell application "Photos"
	set sel to selection
	if (count of sel) is 0 then
		return "EMPTY"
	end if
	` + export + `
	return "EXPORTED"
end tell`
		out, err := runOsa(ctx, script)
		if err != nil {
			lastErr = err
			continue
		}
		switch strings.TrimSpace(out) {
		case "EMPTY":
			os.RemoveAll(dir)
			return nil, errors.New("nothing is selected in Photos: select one or more items there first")
		case "EXPORTED":
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				os.RemoveAll(dir)
				return nil, readErr
			}
			var paths []string
			for _, entry := range entries {
				if !entry.IsDir() {
					paths = append(paths, filepath.Join(dir, entry.Name()))
				}
			}
			if len(paths) == 0 {
				os.RemoveAll(dir)
				return nil, errors.New("Photos exported no files")
			}
			return paths, nil
		}
	}
	os.RemoveAll(dir)
	if lastErr != nil {
		if isPickerCancel(lastErr) {
			return nil, ErrCancelled
		}
		return nil, fmt.Errorf("Photos export failed: %w", lastErr)
	}
	return nil, errors.New("Photos export failed")
}

func runOsa(ctx context.Context, script string) (string, error) {
	out, err := exec.CommandContext(ctx, "osascript", "-e", script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
	}
	return string(out), nil
}

func isPickerCancel(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "user canceled") ||
		strings.Contains(msg, "user cancelled") ||
		strings.Contains(msg, "-128")
}

func pickWindows(ctx context.Context) ([]string, error) {
	const script = `Add-Type -AssemblyName System.Windows.Forms
$dialog = New-Object System.Windows.Forms.OpenFileDialog
$dialog.Title = 'Select images or videos to geolocate'
$dialog.Multiselect = $true
$dialog.Filter = 'Media|*.jpg;*.jpeg;*.png;*.gif;*.webp;*.heic;*.tif;*.tiff;*.bmp;*.mp4;*.mov;*.mkv;*.avi;*.webm;*.m4v|All files|*.*'
if ($dialog.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) {
    $dialog.FileNames | ForEach-Object { Write-Output $_ }
}`
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-STA", "-Command", script).Output()
	if err != nil {
		return nil, fmt.Errorf("file picker failed: %w", err)
	}
	paths := nonEmptyLines(string(out))
	if len(paths) == 0 {
		return nil, ErrCancelled
	}
	return paths, nil
}

func pickLinux(ctx context.Context) ([]string, error) {
	if _, err := exec.LookPath("zenity"); err == nil {
		out, err := exec.CommandContext(ctx, "zenity", "--file-selection", "--multiple",
			"--separator=|", "--title=Select images or videos to geolocate").Output()
		return pickerResult(out, err, "zenity")
	}
	if _, err := exec.LookPath("kdialog"); err == nil {
		home, _ := os.UserHomeDir()
		out, err := exec.CommandContext(ctx, "kdialog", "--getopenfilename", "--multiple",
			"--separate-output", home,
			"Media (*.jpg *.jpeg *.png *.gif *.webp *.heic *.tif *.tiff *.bmp *.mp4 *.mov *.mkv *.avi *.webm *.m4v)|All files (*)").Output()
		return pickerResult(out, err, "kdialog")
	}
	if _, err := exec.LookPath("yad"); err == nil {
		out, err := exec.CommandContext(ctx, "yad", "--file", "--multiple",
			"--separator=|", "--title=Select images or videos to geolocate").Output()
		return pickerResult(out, err, "yad")
	}
	return nil, errors.New("no file picker found: install zenity, kdialog or yad, or type the path in the input")
}

func pickerResult(out []byte, err error, name string) ([]string, error) {
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.TrimSpace(string(out)) == "" {
			return nil, ErrCancelled
		}
		return nil, fmt.Errorf("%s picker failed: %w", name, err)
	}
	paths := splitPickerOutput(string(out))
	if len(paths) == 0 {
		return nil, ErrCancelled
	}
	return paths, nil
}

func splitPickerOutput(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '|'
	})
	var out []string
	for _, field := range fields {
		if trimmed := strings.TrimSpace(field); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
