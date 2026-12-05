package server

import (
	"database/sql"
	"errors"
	"os"
)

// messagePersistence 只观测本轮写入，不重试数据库，也不把数据库错误文本写入事件。
// checkpoint 失败不影响生成；终态落库失败仍必须发布完整快照和 run_complete。
type messagePersistence struct {
	store            *Store
	sessionID, runID string
	checkpointStreak int
	degraded         bool
	finalError       bool
}

func persistenceErrorKind(err error) string {
	var coded interface{ Code() int }
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "missing"
	case errors.Is(err, sql.ErrConnDone):
		return "closed"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.As(err, &coded):
		switch coded.Code() & 0xff {
		case 5, 6:
			return "busy"
		case 8:
			return "readonly"
		case 10:
			return "io"
		case 13:
			return "full"
		}
	}
	return "database"
}

func (p *messagePersistence) report(messageID, stage string, err error) {
	if err != nil {
		slog().Printf("error message.persist: write failed evt=message.persist.failure session_id=%s run_id=%s message_id=%s stage=%s error_kind=%s", p.sessionID, p.runID, messageID, stage, persistenceErrorKind(err))
	}
}

func (p *messagePersistence) checkpoint(message Message) {
	err := p.store.UpdateMessageParts(message.ID, message.Parts)
	if err == nil {
		p.checkpointStreak = 0
		return
	}
	p.checkpointStreak++
	if p.checkpointStreak >= 3 {
		p.degraded = true
	}
	p.report(message.ID, "checkpoint", err)
}

func (p *messagePersistence) finalParts(message Message) error {
	err := p.store.UpdateMessageParts(message.ID, message.Parts)
	if err != nil {
		p.finalError = true
		p.report(message.ID, "final", err)
	}
	return err
}

func (p *messagePersistence) finish(message Message) error {
	// 未写入最终 parts 时不能把旧 checkpoint 标记成完成。
	if err := p.finalParts(message); err != nil {
		return err
	}
	err := p.store.FinishMessage(message.ID)
	if err != nil {
		p.finalError = true
		p.report(message.ID, "finish", err)
	}
	return err
}

func messageSuperseded(message Message) bool {
	if message.Role != "assistant" {
		return false
	}
	for _, part := range message.Parts {
		if part.Type == "finish" && part.Data["superseded"] == true {
			return true
		}
	}
	return false
}
