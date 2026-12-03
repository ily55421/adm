package server

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed systemprompt.txt
var systemPromptTemplate string

const promptContextByteLimit = 32 << 10
const promptTreeEntryLimit = 200

// renderSystemPromptTemplate renders the captured 0.4.9 base prompt and request-specific sections.
func renderSystemPromptTemplate(ws *workspace, modelInfo ModelInfo, tools []toolDef, decision *DecisionSpec) string {
	workdir := filepath.ToSlash(ws.Path)
	gitRepo := "no"
	if _, err := os.Stat(filepath.Join(ws.Path, ".git")); err == nil {
		gitRepo = "yes"
	}

	prompt := strings.NewReplacer(
		"{{WORKDIR}}", workdir,
		"{{GIT_REPO}}", gitRepo,
		"{{TODAY}}", time.Now().Format("2006-01-02"),
		"{{PROJECT_STRUCTURE}}", renderProjectTree(ws)+"\n",
		"{{AVAILABLE_SKILLS}}", renderAvailableSkills(ws),
	).Replace(systemPromptTemplate)
	prompt = strings.ReplaceAll(prompt, "\r\n", "\n")

	if context := readContextFiles(ws); context != "" {
		prompt += "\n\n\n# Project-Specific Context\nMake sure to follow the instructions in the context below.\n<project_context>\n\n" + context + "\n\n</project_context>"
	}
	if preferences := readUserPreferences(ws); preferences != "" {
		prompt += "\n\n\n\n# User context\nThe following is personal content added by the user that they'd like you to follow no matter what project you're working in.\n<user_preferences>\n\n" + preferences + "\n\n</user_preferences>"
	}
	if memory := ws.renderProjectMemory(); memory != "" {
		prompt += "\n\n\n\n" + memory
	}
	if decision != nil {
		prompt += "\n" + buildDecisionContract(decision)
	}
	return prompt
}

func projectTreeDepth(ws *workspace) int {
	depth := 2
	options, _ := ws.config.Merged()["options"].(map[string]any)
	if value, ok := numArg(options["project_tree_depth"]); ok && int(value) != 0 {
		depth = int(value)
	}
	if depth < 1 {
		return 1
	}
	if depth > 8 {
		return 8
	}
	return depth
}

func renderProjectTree(ws *workspace) string {
	lines := []string{
		"Snapshot of the project file tree (depth-limited). Before reading or editing a file, verify its path against this tree. If a needed file is not listed here, discover it with the ls or glob tool first — do not guess paths that are absent from this tree.",
		".",
	}
	count := 0
	var walk func(string, int, string)
	walk = func(dir string, depth int, prefix string) {
		if depth <= 0 || count >= promptTreeEntryLimit {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		filtered := make([]os.DirEntry, 0, len(entries))
		for _, entry := range entries {
			if promptTreeIgnored(entry.Name(), entry.IsDir()) {
				continue
			}
			filtered = append(filtered, entry)
		}
		sort.SliceStable(filtered, func(i, j int) bool {
			left, right := filtered[i], filtered[j]
			if left.IsDir() != right.IsDir() {
				return left.IsDir()
			}
			li, ri := strings.ToLower(left.Name()), strings.ToLower(right.Name())
			if li != ri {
				return li < ri
			}
			return left.Name() < right.Name()
		})
		for i, entry := range filtered {
			if count >= promptTreeEntryLimit {
				lines = append(lines, prefix+"└── ... (entry limit reached)")
				return
			}
			count++
			last := i == len(filtered)-1
			branch, continuation := "├── ", "│   "
			if last {
				branch, continuation = "└── ", "    "
			}
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			lines = append(lines, prefix+branch+name)
			if entry.IsDir() {
				walk(filepath.Join(dir, entry.Name()), depth-1, prefix+continuation)
			}
		}
	}
	walk(ws.Path, projectTreeDepth(ws), "")
	return strings.Join(lines, "\n")
}

func promptTreeIgnored(name string, isDir bool) bool {
	if !isDir {
		return false
	}
	switch name {
	case ".git", ".admx", ".admAgent", "node_modules", "vendor", "dist", "build", "target", "out", "bin", "obj", "__pycache__", "coverage", "generated":
		return true
	}
	return false
}

func configuredContextPaths(ws *workspace, key string, defaults []string, relativeToWorkspace bool) []string {
	options, _ := ws.config.Merged()["options"].(map[string]any)
	var values []string
	switch raw := options[key].(type) {
	case []any:
		for _, item := range raw {
			if value, ok := item.(string); ok && value != "" {
				values = append(values, value)
			}
		}
	case []string:
		values = append(values, raw...)
	}
	if len(values) == 0 {
		values = append(values, defaults...)
	}
	for i, value := range values {
		if relativeToWorkspace && !filepath.IsAbs(value) {
			values[i] = filepath.Join(ws.Path, value)
		} else {
			values[i] = filepath.Clean(value)
		}
	}
	return values
}

func renderPromptFiles(paths []string) string {
	return renderPromptFilesWithOrder(paths, false)
}

func renderPromptFilesInOrder(paths []string) string {
	return renderPromptFilesWithOrder(paths, true)
}

func canonicalPromptPath(filePath string) string {
	if goos() != "windows" {
		return filePath
	}
	absolute, err := filepath.Abs(filePath)
	if err != nil {
		return filePath
	}
	volume := filepath.VolumeName(absolute)
	current := volume + string(filepath.Separator)
	for _, component := range strings.FieldsFunc(strings.TrimPrefix(absolute, volume), func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if entries, err := os.ReadDir(current); err == nil {
			for _, entry := range entries {
				if strings.EqualFold(entry.Name(), component) {
					component = entry.Name()
					break
				}
			}
		}
		current = filepath.Join(current, component)
	}
	return current
}
func renderPromptFilesWithOrder(paths []string, normalOrder bool) string {
	seen := make(map[string]bool)
	var blocks []string
	total := 0
	appendFile := func(filePath string) bool {
		filePath = canonicalPromptPath(filePath)
		key := filepath.Clean(filePath)
		if goos() == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return true
		}
		seen[key] = true
		remaining := promptContextByteLimit - total
		if remaining <= 0 {
			return false
		}
		file, err := os.Open(filePath)
		if err != nil {
			return true
		}
		data, readErr := io.ReadAll(io.LimitReader(file, int64(remaining)+1))
		_ = file.Close()
		if readErr != nil || len(data) == 0 {
			return true
		}
		wasTruncated := len(data) > remaining
		if wasTruncated {
			data = data[:remaining]
			for len(data) > 0 && !utf8.Valid(data) {
				data = data[:len(data)-1]
			}
		}
		if len(data) == 0 {
			return false
		}
		blocks = append(blocks, fmt.Sprintf("<file path=\"%s\">\n%s\n</file>", xmlPromptEscape(filePath), string(data)))
		total += len(data)
		return !wasTruncated && total < promptContextByteLimit
	}
	for step := 0; step < len(paths); step++ {
		i := len(paths) - 1 - step
		if normalOrder {
			i = step
		}
		path := paths[i]
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.Mode().IsRegular() {
			if !appendFile(path) {
				break
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		var files []string
		_ = filepath.WalkDir(path, func(filePath string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || !entry.Type().IsRegular() {
				return nil
			}
			files = append(files, filePath)
			if len(files) >= 200 {
				return filepath.SkipAll
			}
			return nil
		})
		for _, filePath := range files {
			if !appendFile(filePath) {
				return strings.Join(blocks, "\n\n")
			}
		}
		if total >= promptContextByteLimit {
			break
		}
	}
	return strings.Join(blocks, "\n\n")
}

func readContextFiles(ws *workspace) string {
	paths := configuredContextPaths(ws, "context_paths", defaultContextPaths, true)
	return renderPromptFiles(paths)
}

func readUserPreferences(ws *workspace) string {
	paths := configuredContextPaths(ws, "global_context_paths", defaultGlobalContextPaths(), false)
	return renderPromptFiles(paths)
}

func renderAvailableSkills(ws *workspace) string {
	var b strings.Builder
	for _, skill := range listSkills(ws) {
		b.WriteString("  <skill>\n")
		fmt.Fprintf(&b, "    <name>%s</name>\n", xmlPromptEscape(skill.Name))
		fmt.Fprintf(&b, "    <description>%s</description>\n", xmlPromptEscape(skill.Description))
		fmt.Fprintf(&b, "    <location>%s</location>\n", xmlPromptEscape(skill.ID))
		if strings.HasPrefix(skill.ID, "admAgent://") {
			b.WriteString("    <type>builtin</type>\n")
		}
		b.WriteString("  </skill>\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func xmlPromptEscape(value string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	).Replace(value)
}
