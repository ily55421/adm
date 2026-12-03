package server

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// 附件说明：带附件的用户消息末尾追加给模型看的文本（原版 0.4.7 实测，2026-11-26 隔离实例 + 假 LLM 抓包，
// 原文见 doc/adm-server-embedded-parity.md §5.9）：
//
//	<prompt>\n\n
//	<system_info>\n<每个附件一行>\n</system_info>\n
//	<system_info>The files below have been attached by the user, consider them in your response</system_info>\n
//	<file path='<文本附件绝对路径>'>\n\n\n\n</file>\n        （每个文本类附件一个；内容留空——原版主请求同样留空，让模型用 view 读）
//
// 每个附件一行：文本类 → 用 view 分段读取；图片 → 图片内容描述（只在主模型不支持图片时走视觉桥）；
// 其它格式 → 暂不支持。非图片行在前、图片行在后（实测：文本 + 图片混合时文本行在图片行之前）。
// 后两个块只在有文本类附件时出现（实测样本都带文本附件；纯图片、纯二进制的形态属推断）。

const attachedFilesNotice = "<system_info>The files below have been attached by the user, consider them in your response</system_info>"

// textViewableMimes 是 view 工具能按文本读取的非 text/* 类型（与前端 attach.js 的 isSupportedMime 一致）。
// 原版服务端的判定规则无法从单个样本还原（实测只有 text/plain 与 application/octet-stream 两例）。
var textViewableMimes = map[string]bool{
	"application/json":       true,
	"application/jsonl":      true,
	"application/ndjson":     true,
	"application/x-ndjson":   true,
	"application/xml":        true,
	"application/yaml":       true,
	"application/x-yaml":     true,
	"application/javascript": true,
}

func isTextAttachment(mime string) bool {
	m := strings.ToLower(strings.TrimSpace(mime))
	return strings.HasPrefix(m, "text/") || textViewableMimes[m]
}

// attachmentNotes 是一轮用户消息的附件说明。
type attachmentNotes struct {
	infoBlock string // <system_info> 块（附件行），标题生成请求只用这一块
	notice    string // 追加到本轮用户消息末尾的完整文本
}

// buildAttachmentNotes 生成附件说明；没有需要说明的附件时两个字段都为空。
// 同一轮只调用一次：文本附件在这里落盘，重复调用会落到不同目录。
func (ws *workspace) buildAttachmentNotes(ctx context.Context, prompt string, atts []Attachment) attachmentNotes {
	if len(atts) == 0 {
		return attachmentNotes{}
	}
	lines, textPaths := ws.attachmentLines(ctx, prompt, atts)
	if len(lines) == 0 {
		return attachmentNotes{}
	}
	info := "<system_info>\n" + strings.Join(lines, "\n") + "\n</system_info>"
	note := "\n\n" + info + "\n"
	if len(textPaths) > 0 {
		note += attachedFilesNotice + "\n"
		for _, p := range textPaths {
			// <file path='…'> 里路径保持系统原样（Windows 为反斜杠）
			note += "<file path='" + filepath.FromSlash(p) + "'>\n\n\n\n</file>\n"
		}
	}
	return attachmentNotes{infoBlock: info, notice: note}
}

// attachmentLines 生成 <system_info> 块里的附件行：非图片行在前、图片行在后。
// textPaths 按顺序记录文本类附件落盘后的路径（给模型看的正斜杠形态）。
func (ws *workspace) attachmentLines(ctx context.Context, prompt string, atts []Attachment) (lines []string, textPaths []string) {
	var imageLines []string
	bridge := !ws.activeModelSupportsImages()
	for _, att := range atts {
		if strings.HasPrefix(att.MimeType, "image/") {
			if bridge {
				imageLines = append(imageLines, ws.imageAttachmentLine(ctx, att, prompt))
			}
			continue
		}
		name := att.FileName
		if name == "" && att.FilePath != "" {
			name = filepath.Base(att.FilePath)
		}
		if name == "" {
			name = "attachment"
		}
		if !isTextAttachment(att.MimeType) {
			lines = append(lines, fmt.Sprintf("⚠ 附件 '%s'（%s）暂不支持：view 只能读文本与图片（PNG/JPEG/GIF/WebP/BMP），该格式无法读取。请直接告知用户此附件无法分析，不要尝试用工具读取。", name, att.MimeType))
			continue
		}
		path := ws.saveAttachment(att)
		textPaths = append(textPaths, path)
		lines = append(lines, fmt.Sprintf("- 附件 '%s'（%s，路径: %s）: 用 view 工具分段读取（可用 offset/limit 控制行范围），不要一次读完整个文件。", name, att.MimeType, path))
	}
	return append(lines, imageLines...), textPaths
}

// imageAttachmentLine 生成一条图片附件的说明行（描述失败时是原版同形的失败行）。
func (ws *workspace) imageAttachmentLine(ctx context.Context, att Attachment, prompt string) string {
	name := att.FileName
	if name == "" && att.FilePath != "" {
		name = filepath.Base(att.FilePath)
	}
	path := ws.saveAttachment(att)
	dataURL, ok := ws.attachmentDataURL(att)
	if !ok {
		return fmt.Sprintf("⚠ 附件 '%s' 图片识别失败（无法读取图片数据）。请直接告知用户图片识别服务暂不可用，建议重新截图上传后重试，不要尝试用工具读取该图片。", name)
	}
	desc, err := ws.describeImageCached(ctx, dataURL, prompt)
	if err != nil {
		return fmt.Sprintf("⚠ 附件 '%s' 图片识别失败（%v）。请直接告知用户图片识别服务暂不可用，建议重新截图上传后重试，不要尝试用工具读取该图片。", name, err)
	}
	return fmt.Sprintf("- 附件 '%s'（%s，路径: %s）: 图片内容描述: %s", name, att.MimeType, path, desc)
}
