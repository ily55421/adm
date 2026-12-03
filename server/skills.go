package server

import (
	"embed"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

//go:embed skills/*.md
var builtinSkillsFS embed.FS

// builtinSkillOrder 是内置 system skills 的顺序（与真实 server 一致：
// admAgent-config、admAgent-hooks、git-commit、jq）。
var builtinSkillOrder = []string{"admAgent-config", "admAgent-hooks", "git-commit", "jq"}

// skillFrontmatter 解析 SKILL.md 头部的 name/description/user-invocable。
var skillFrontmatter = regexp.MustCompile(`(?m)^(name|description|user-invocable|label):\s*(.*)$`)

// parseSkillMeta 从 SKILL.md 文本解析元信息。
func parseSkillMeta(content string) (name, description string, userInvocable bool) {
	lines := strings.SplitN(content, "---", 3)
	body := ""
	if len(lines) >= 3 {
		body = lines[1]
	} else {
		body = lines[0]
	}
	for _, m := range skillFrontmatter.FindAllStringSubmatch(body, -1) {
		key := strings.TrimSpace(m[1])
		val := strings.TrimSpace(m[2])
		switch key {
		case "name":
			name = val
		case "description":
			description = val
		case "user-invocable":
			userInvocable = val == "true"
		}
	}
	return name, description, userInvocable
}

// skillPaths 返回当前工作区声明的 skills_paths；缺省时使用约定路径。
func skillPaths(ws *workspace) []string {
	if ws == nil {
		return nil
	}
	var paths []string
	opts := ws.config.Merged()
	if raw, ok := opts["options"].(map[string]any); ok {
		if configured, ok := raw["skills_paths"].([]any); ok {
			for _, path := range configured {
				if value, ok := path.(string); ok {
					paths = append(paths, value)
				}
			}
		}
	}
	if len(paths) == 0 {
		paths = defaultSkillsPaths(ws.Path)
	}
	return paths
}

// skillPathsFingerprint 仅读取目录项与文件元信息，文件变化或增删时使元数据缓存失效。
func skillPathsFingerprint(paths []string) string {
	var signature strings.Builder
	for _, dir := range paths {
		signature.WriteString(dir)
		signature.WriteByte(0)
		entries, err := os.ReadDir(dir)
		if err != nil {
			signature.WriteString("missing\x00")
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			skillPath := filepath.Join(dir, entry.Name(), "SKILL.md")
			info, err := os.Stat(skillPath)
			if err != nil {
				signature.WriteString(entry.Name() + ":missing\x00")
				continue
			}
			signature.WriteString(entry.Name())
			signature.WriteByte(':')
			signature.WriteString(strconv.FormatInt(info.Size(), 10))
			signature.WriteByte(':')
			signature.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
			signature.WriteByte(0)
		}
	}
	return signature.String()
}

func cloneSkillInfos(in []SkillInfo) []SkillInfo {
	return append([]SkillInfo(nil), in...)
}

func userSkills(ws *workspace, paths []string) []SkillInfo {
	seen := map[string]bool{}
	for _, name := range builtinSkillOrder {
		data, err := builtinSkillsFS.ReadFile("skills/" + name + ".md")
		if err == nil {
			skName, _, _ := parseSkillMeta(string(data))
			if skName == "" {
				skName = name
			}
			seen[skName] = true
		}
	}
	var out []SkillInfo
	for _, dir := range paths {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			skillPath := filepath.Join(dir, entry.Name(), "SKILL.md")
			data, err := os.ReadFile(skillPath)
			if err != nil {
				continue
			}
			name, description, invocable := parseSkillMeta(string(data))
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, SkillInfo{ID: skillPath, Name: name, Description: description, Label: "user:" + name, Source: "user", UserInvocable: invocable})
		}
	}
	return out
}

// listSkills 列出内置与用户技能；用户技能元数据按目录/file stat 指纹缓存。
func listSkills(ws *workspace) []SkillInfo {
	var out []SkillInfo
	for _, name := range builtinSkillOrder {
		data, err := builtinSkillsFS.ReadFile("skills/" + name + ".md")
		if err != nil {
			continue
		}
		skName, desc, _ := parseSkillMeta(string(data))
		if skName == "" {
			skName = name
		}
		out = append(out, SkillInfo{ID: "admAgent://skills/" + skName + "/SKILL.md", Name: skName, Description: desc, Label: "system:" + skName, Source: "system"})
	}
	if ws == nil {
		return out
	}
	paths := skillPaths(ws)
	key := skillPathsFingerprint(paths)
	ws.cacheMu.Lock()
	if ws.skillCacheKey == key {
		cached := cloneSkillInfos(ws.skillCache)
		ws.cacheMu.Unlock()
		return append(out, cached...)
	}
	ws.cacheMu.Unlock()
	users := userSkills(ws, paths)
	ws.cacheMu.Lock()
	ws.skillCacheKey = key
	ws.skillCache = cloneSkillInfos(users)
	ws.cacheMu.Unlock()
	return append(out, users...)
}

// readSkill 按 id 读取 skill 内容（内置走嵌入 FS，其余按路径）。
func readSkill(ws *workspace, id string) (content string, info SkillInfo, ok bool) {
	all := listSkills(ws)
	for _, s := range all {
		if s.ID == id || s.Name == id {
			if strings.HasPrefix(s.ID, "admAgent://skills/") {
				name := strings.TrimSuffix(strings.TrimPrefix(s.ID, "admAgent://skills/"), "/SKILL.md")
				if data, err := builtinSkillsFS.ReadFile("skills/" + name + ".md"); err == nil {
					return string(data), s, true
				}
			} else if data, err := os.ReadFile(s.ID); err == nil {
				return string(data), s, true
			}
		}
	}
	return "", SkillInfo{}, false
}

// routeSkills 处理 /v1/workspaces/{id}/skills[/read]。
func (s *Server) routeSkills(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		skills := listSkills(ws)
		if skills == nil {
			skills = []SkillInfo{}
		}
		jsonEncode(w, http.StatusOK, skills)
		return
	}
	switch sub[0] {
	case "read":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body ReadSkillRequest
		if !decodeJSON(w, r, &body) {
			return
		}
		if body.SkillID == "" {
			jsonError(w, http.StatusBadRequest, "skill_id is required")
			return
		}
		content, info, ok := readSkill(ws, body.SkillID)
		if !ok {
			jsonError(w, http.StatusNotFound, "skill not found: "+body.SkillID)
			return
		}
		resp := ReadSkillResponse{Content: base64.StdEncoding.EncodeToString([]byte(content))}
		resp.Result.Name = info.Name
		resp.Result.Description = info.Description
		resp.Result.Source = info.Source
		resp.Result.Builtin = strings.HasPrefix(info.ID, "admAgent://")
		jsonEncode(w, http.StatusOK, resp)
	case "reload":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		states := []SkillState{}
		for _, sk := range listSkills(ws) {
			states = append(states, SkillState{Name: sk.Name, Path: sk.ID, State: 0})
		}
		ws.broker.Publish("skills_event", "created", map[string]any{"states": states})
		w.WriteHeader(http.StatusOK)
	default:
		jsonError(w, http.StatusNotFound, "unknown skills endpoint")
	}
}

// ===== 项目初始化接口 =====

// projectNeedsInit 判定是否需要项目初始化。实测原版（v0.4.7）规则：
//   - initialize_as 文件已存在 → false
//   - 目录里没有可见项目文件（.git/.admAgent 等点开头项不算）→ false
//   - 否则 → true
func projectNeedsInit(ws *workspace) bool {
	name := ws.config.OptionsString("initialize_as", "AGENTS.md")
	if name == "" {
		name = "AGENTS.md"
	}
	if _, err := os.Stat(filepath.Join(ws.Path, name)); err == nil {
		return false
	}
	return hasVisibleEntries(ws.Path)
}

// hasVisibleEntries 判断目录里是否存在非隐藏条目。
func hasVisibleEntries(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		return true
	}
	return false
}

// projectInit 标记项目已初始化（创建 initialize_as 文件的空骨架）。
func projectInit(ws *workspace) error {
	name := ws.config.OptionsString("initialize_as", "AGENTS.md")
	if name == "" {
		name = "AGENTS.md"
	}
	p := filepath.Join(ws.Path, name)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	tmpl := "# AGENTS.md\n\n本项目的 agent 指引（由 admAgent 内嵌 server 初始化生成）。\n\n## 项目结构\n\n- TODO: 补充目录与模块说明\n\n## 约定\n\n- TODO: 补充构建/测试命令与代码约定\n"
	return os.WriteFile(p, []byte(tmpl), 0o644)
}

// projectInitPrompt 返回初始化提示（发给 agent 生成 AGENTS.md）。
func projectInitPrompt(ws *workspace) string {
	name := ws.config.OptionsString("initialize_as", "AGENTS.md")
	if name == "" {
		name = "AGENTS.md"
	}
	return "请浏览当前项目的目录结构与关键文件，然后创建 `" + name +
		"`：写一份面向 AI 编程助手的项目指引，包含项目结构地图、构建/测试/运行命令、" +
		"代码约定与注意事项。保持简洁（不超过 80 行），只写对后续开发有实际帮助的信息。"
}
