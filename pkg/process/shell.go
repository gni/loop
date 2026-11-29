package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ShellSpec describes the resolved interactive/tool command shell for the host OS.
type ShellSpec struct {
	Executable string
	ArgsPrefix []string
	IsPOSIX    bool
	IsBash     bool
	Found      bool
}

// ResolveShell locates the best available command shell for the host OS.
// On Unix systems it prefers bash and falls back to sh.
// On Windows it prefers bash / Git Bash, then pwsh, powershell, and cmd.exe.
func ResolveShell() ShellSpec {
	if runtime.GOOS == "windows" {
		return resolveWindowsShell()
	}
	if path, err := exec.LookPath("bash"); err == nil {
		return ShellSpec{Executable: path, ArgsPrefix: []string{"-c"}, IsPOSIX: true, IsBash: true, Found: true}
	}
	if path, err := exec.LookPath("sh"); err == nil {
		return ShellSpec{Executable: path, ArgsPrefix: []string{"-c"}, IsPOSIX: true, IsBash: false, Found: true}
	}
	return ShellSpec{Executable: "bash", ArgsPrefix: []string{"-c"}, IsPOSIX: true, IsBash: true, Found: false}
}

func resolveWindowsShell() ShellSpec {
	if path, err := exec.LookPath("bash"); err == nil && !isWindowsSystemBashStub(path) {
		return ShellSpec{Executable: path, ArgsPrefix: []string{"-c"}, IsPOSIX: true, IsBash: true, Found: true}
	}
	for _, candidate := range windowsGitBashCandidates() {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return ShellSpec{Executable: candidate, ArgsPrefix: []string{"-c"}, IsPOSIX: true, IsBash: true, Found: true}
		}
	}
	if path, err := exec.LookPath("pwsh"); err == nil {
		return ShellSpec{
			Executable: path,
			ArgsPrefix: []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command"},
			Found:      true,
		}
	}
	if path, err := exec.LookPath("powershell"); err == nil {
		return ShellSpec{
			Executable: path,
			ArgsPrefix: []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command"},
			Found:      true,
		}
	}
	if comspec := strings.TrimSpace(os.Getenv("COMSPEC")); comspec != "" {
		return ShellSpec{Executable: comspec, ArgsPrefix: []string{"/C"}, Found: true}
	}
	if path, err := exec.LookPath("cmd.exe"); err == nil {
		return ShellSpec{Executable: path, ArgsPrefix: []string{"/C"}, Found: true}
	}
	return ShellSpec{Executable: "cmd.exe", ArgsPrefix: []string{"/C"}, Found: false}
}

// isWindowsSystemBashStub avoids picking C:\Windows\System32\bash.exe when WSL
// is unconfigured, preferring Git Bash or native PowerShell/cmd instead.
func isWindowsSystemBashStub(path string) bool {
	cleaned := strings.ToLower(filepath.Clean(path))
	return strings.HasSuffix(cleaned, `\system32\bash.exe`) || strings.HasSuffix(cleaned, `/system32/bash.exe`)
}

func windowsGitBashCandidates() []string {
	var candidates []string
	seen := make(map[string]bool)
	add := func(dir string) {
		if dir == "" {
			return
		}
		p := filepath.Join(dir, "Git", "bin", "bash.exe")
		key := strings.ToLower(p)
		if !seen[key] {
			seen[key] = true
			candidates = append(candidates, p)
		}
	}
	add(os.Getenv("ProgramFiles"))
	add(os.Getenv("ProgramFiles(x86)"))
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		p := filepath.Join(localApp, "Programs", "Git", "bin", "bash.exe")
		key := strings.ToLower(p)
		if !seen[key] {
			seen[key] = true
			candidates = append(candidates, p)
		}
	}
	add(`C:\Program Files`)
	return candidates
}

// ShellCommandArgs returns the executable, full argument list, and shell spec
// needed to execute command on the current host.
func ShellCommandArgs(command string) (string, []string, ShellSpec) {
	shell := ResolveShell()
	args := make([]string, 0, len(shell.ArgsPrefix)+1)
	args = append(args, shell.ArgsPrefix...)
	args = append(args, command)
	return shell.Executable, args, shell
}
