package server

import (
	"net/http"
	"sync/atomic"
	"testing"
)

func TestAgentTextAnswerCompletesWithoutForcingTools(t *testing.T) {
	for _, tc := range []struct {
		name, prompt, answer string
	}{
		{
			name:   "能力介绍",
			prompt: "你能做什么？",
			answer: "我可以阅读、搜索、修改代码、修复 bug、运行测试，也可以直接回答问题。",
		},
		{
			name:   "纯推理问题",
			prompt: "袋子里有三种口味的糖果，至少取几颗才能保证有两颗同口味？请直接回答，不使用工具。",
			answer: "至少取 4 颗。最坏情况下前 3 颗口味各不相同，第 4 颗必定与其中一颗同口味。",
		},
		{
			name:   "包含操作动词的技术问答",
			prompt: "如何修复 Go 中的数据竞争？解释即可。",
			answer: "可以用互斥锁保护共享变量，或通过 channel 传递数据以避免并发读写。",
		},
		{
			name:   "用户提供代码的分析",
			prompt: "分析这段代码为什么输出 2：x := 1; x++; fmt.Println(x)",
			answer: "x 从 1 开始，执行 x++ 后变成 2，因此输出 2。",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			ws, sess, events, _, done := newAgentStreamFixtureWithPrompt(t, tc.prompt, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				agentStreamChunk(w, mustJSON(map[string]any{"choices": []any{
					map[string]any{"delta": map[string]string{"content": tc.answer}},
				}}))
				agentStreamChunk(w, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
				agentStreamChunk(w, "[DONE]")
			})
			_, rc := agentStreamCollectComplete(t, events)
			agentStreamAwaitSignal(t, done)
			if rc.Error != "" || rc.Cancelled || rc.EmptyOutput || rc.Text != tc.answer {
				t.Fatalf("正常回答的结束状态异常: %+v", rc)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("完整回答后又请求了模型: 主请求次数=%d，期望 1", got)
			}
			messages, err := ws.store.ListMessages(sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 2 {
				t.Fatalf("完整回答后插入了额外消息: 共 %d 条，期望一问一答", len(messages))
			}
			if messages[0].Role != "user" || messages[0].Parts[0].Text() != tc.prompt || messages[1].Role != "assistant" || messages[1].ID != rc.MessageID {
				t.Fatalf("一问一答消息关联异常: %+v", messages)
			}
			last := messages[1].Parts[len(messages[1].Parts)-1]
			if last.Type != "finish" || last.Data["reason"] != "stop" {
				t.Fatalf("正常 stop 未保存: %+v", last)
			}
		})
	}
}
