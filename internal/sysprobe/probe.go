// Package sysprobe inspects the machine geohunt runs on and decides which
// capabilities are available: CPU, RAM, GPU backend, optional binaries and the
// resulting hardware tier that drives default frame counts and model choices.
package sysprobe

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// KnownTools are the optional external binaries geohunt can take advantage of.
var KnownTools = []string{
	"ollama", "ffmpeg", "ffprobe", "exiftool", "tesseract", "yt-dlp", "vips", "tachyon",
}

// GPU describes one graphics device (or the CPU fallback).
type GPU struct {
	Name    string
	Kind    string // apple, nvidia, amd, intel, none
	Backend string // metal, cuda, rocm, vulkan, cpu
}

// Profile is a snapshot of the machine.
type Profile struct {
	OS            string
	Arch          string
	CPUs          int
	RAMGB         int
	GPUs          []GPU
	Tools         map[string]string // tool name -> resolved path
	Tier          int
	TierName      string
	MaxFrames     int
	MaxDim        int
	DefaultModel  string
	FallbackModel string
	Notes         []string
}

// Look resolves a binary on PATH.
func Look(name string) (string, bool) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", false
	}
	return p, true
}

// Has reports whether an optional tool was detected.
func (p Profile) Has(name string) bool {
	_, ok := p.Tools[name]
	return ok
}

// ToolPath returns the resolved path of an optional tool.
func (p Profile) ToolPath(name string) (string, bool) {
	path, ok := p.Tools[name]
	return path, ok
}

// Probe inspects the current machine and returns its profile.
func Probe() Profile {
	p := Profile{
		OS:    runtime.GOOS,
		Arch:  runtime.GOARCH,
		CPUs:  runtime.NumCPU(),
		Tools: map[string]string{},
	}
	p.RAMGB = detectRAMGB()
	for _, tool := range KnownTools {
		if path, ok := Look(tool); ok {
			p.Tools[tool] = path
		}
	}
	p.GPUs = detectGPUs(p)

	switch {
	case p.RAMGB >= 16:
		p.Tier = 1
		p.TierName = "High-RAM / GPU"
		p.MaxFrames = 6
		p.MaxDim = 1600
		p.DefaultModel = "qwen2.5vl:7b"
		p.FallbackModel = "qwen3-vl:8b"
	case p.RAMGB >= 8:
		p.Tier = 2
		p.TierName = "Mid-range"
		p.MaxFrames = 3
		p.MaxDim = 1024
		p.DefaultModel = "qwen2.5vl:3b"
		p.FallbackModel = "moondream"
	default:
		p.Tier = 3
		p.TierName = "Thin client"
		p.MaxFrames = 2
		p.MaxDim = 768
		p.DefaultModel = "moondream"
		p.FallbackModel = "qwen2.5vl:3b"
	}

	if p.OS == "darwin" && p.Arch == "arm64" {
		p.Notes = append(p.Notes, "Apple Silicon detected: Ollama uses the Metal GPU automatically.")
	}
	if p.Tier == 3 {
		p.Notes = append(p.Notes, "Local inference may be slow on this machine: consider --ollama-host http://<lan-or-tailscale-host>:11434")
		if !p.Has("tesseract") && !p.Has("exiftool") {
			p.Notes = append(p.Notes, "Thin client without OCR or EXIF tools: install tesseract and exiftool for a useful fallback.")
		}
	}
	return p
}

// CheckServer reports whether something accepts TCP connections at addr.
func CheckServer(addr string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func detectRAMGB() int {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
		if err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil && n > 0 {
				return int(n / (1 << 30))
			}
		}
	case "linux":
		f, err := os.Open("/proc/meminfo")
		if err == nil {
			defer f.Close()
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				line := sc.Text()
				if strings.HasPrefix(line, "MemTotal:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil && kb > 0 {
							return int(kb / (1024 * 1024))
						}
					}
				}
			}
		}
	case "windows":
		out, err := exec.Command("wmic", "OS", "get", "TotalVisibleMemorySize", "/value").Output()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "TotalVisibleMemorySize=") {
					if kb, err := strconv.ParseInt(strings.TrimPrefix(line, "TotalVisibleMemorySize="), 10, 64); err == nil && kb > 0 {
						return int(kb / (1024 * 1024))
					}
				}
			}
		}
		out, err = exec.Command("powershell", "-NoProfile", "-Command",
			"(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory").Output()
		if err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil && n > 0 {
				return int(n / (1 << 30))
			}
		}
	}
	return 8 // conservative assumption when detection fails
}

func detectGPUs(p Profile) []GPU {
	var gpus []GPU
	if p.OS == "darwin" {
		if p.Arch == "arm64" {
			gpus = append(gpus, GPU{Name: "Apple Silicon GPU", Kind: "apple", Backend: "metal"})
		} else {
			gpus = append(gpus, GPU{Name: "Intel Mac GPU", Kind: "intel", Backend: "metal"})
		}
	}
	if path, ok := Look("nvidia-smi"); ok {
		out, err := exec.Command(path, "--query-gpu=name", "--format=csv,noheader").Output()
		if err == nil {
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if name := strings.TrimSpace(line); name != "" {
					gpus = append(gpus, GPU{Name: name, Kind: "nvidia", Backend: "cuda"})
				}
			}
		}
	}
	if p.OS == "linux" {
		if _, ok := Look("rocm-smi"); ok {
			gpus = append(gpus, GPU{Name: "AMD GPU (ROCm)", Kind: "amd", Backend: "rocm"})
		}
	}
	if len(gpus) == 0 {
		gpus = append(gpus, GPU{Name: "CPU", Kind: "none", Backend: "cpu"})
	}
	return gpus
}
