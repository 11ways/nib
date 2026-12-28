package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/11ways/nib/internal/names"
)

// ManagedFolder is where an organization's settings for Claude Code lie on this system.
func ManagedFolder() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/ClaudeCode"
	case "windows":
		return `C:\Program Files\ClaudeCode`
	}
	return "/etc/claude-code"
}

// InstructionExcludes are the globs of the CLAUDE.md files the user keeps from Claude Code (claudeMdExcludes) in a session started in
// directory, those of every settings file together, as they are now. A file that is missing or broken adds none. What reaches Claude Code
// another way, with --settings, from a server or by device management, is not seen.
func InstructionExcludes(directory, home, managed string, env func(string) string) []string {
	files := []string{filepath.Join(managed, "managed-settings.json")}
	// Glob gives them in order, and none for a folder that is not there; Claude Code skips hidden ones.
	dropped, _ := filepath.Glob(filepath.Join(managed, "managed-settings.d", "*.json"))
	for _, file := range dropped {
		if !strings.HasPrefix(filepath.Base(file), ".") {
			files = append(files, file)
		}
	}
	files = append(files,
		filepath.Join(localFolder(directory, home), ".claude", "settings.local.json"),
		filepath.Join(directory, ".claude", "settings.json"),
		filepath.Join(ConfigFolder(home, env), "settings.json"))
	var globs []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var settings struct {
			Excludes []string `json:"claudeMdExcludes"`
		}
		if json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &settings) == nil {
			globs = append(globs, settings.Excludes...)
		}
	}
	return globs
}

// localFolder is the folder whose settings.local.json holds in directory: the top of its repository, the main checkout's in a worktree, else
// directory itself, as it also is on Windows and where that top is the home folder.
func localFolder(directory, home string) string {
	root, common := names.Repository(directory)
	if root == "" || runtime.GOOS == "windows" {
		return directory
	}
	if filepath.Base(common) == ".git" {
		root = filepath.Dir(common)
	}
	if real, err := filepath.EvalSymlinks(home); root == home || err == nil && root == real {
		return directory
	}
	return root
}
