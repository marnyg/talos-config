// SSE parsing for Stream. OpenRouter sends `data: {chunk}` events, keep-
// alive comments (`: OPENROUTER PROCESSING`), an error chunk if the
// provider fails after the headers went out, usage on the last chunk,
// and `data: [DONE]`. Tool calls arrive in fragments keyed by index.
package llm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type wireChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error *wireError `json:"error"`
}

func readStream(r io.Reader, onDelta func(Delta)) (Response, error) {
	out := Response{Message: Message{Role: "assistant"}}
	var text strings.Builder
	calls := map[int]*ToolCall{}
	done, finished := false, false

	handle := func(data string) error {
		if data == "[DONE]" {
			done = true
			return nil
		}
		var ch wireChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return fmt.Errorf("llm: decode stream chunk: %w", err)
		}
		if ch.Model != "" {
			out.Model = ch.Model
		}
		if ch.Usage != nil {
			out.Usage = Usage{In: ch.Usage.PromptTokens, Out: ch.Usage.CompletionTokens, USD: ch.Usage.Cost}
		}
		if ch.Error != nil {
			return bodyError(ch.Error)
		}
		for _, choice := range ch.Choices {
			d := choice.Delta
			if d.Content != "" {
				text.WriteString(d.Content)
				onDelta(Delta{Content: d.Content})
			}
			for _, tc := range d.ToolCalls {
				call := calls[tc.Index]
				if call == nil {
					call = &ToolCall{Type: "function"}
					calls[tc.Index] = call
				}
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Type != "" {
					call.Type = tc.Type
				}
				if tc.Function.Name != "" {
					startsNow := call.Function.Name == ""
					call.Function.Name += tc.Function.Name
					if startsNow {
						onDelta(Delta{Tool: tc.Function.Name})
					}
				}
				call.Function.Arguments += tc.Function.Arguments
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				out.FinishReason = *choice.FinishReason
				finished = true
			}
		}
		return nil
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var data []string // one event's data lines; an event ends at a blank line
	flush := func() error {
		if len(data) == 0 {
			return nil
		}
		ev := strings.Join(data, "\n")
		data = data[:0]
		return handle(ev)
	}
	var err error
	for !done && sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			err = flush()
		case strings.HasPrefix(line, ":"):
			// keep-alive comment
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if err != nil {
			break
		}
	}
	if err == nil && !done {
		if err = sc.Err(); err != nil {
			err = fmt.Errorf("llm: read stream: %w", err)
		} else {
			err = flush()
		}
	}

	out.Message.Content = text.String()
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		out.Message.ToolCalls = append(out.Message.ToolCalls, *calls[i])
	}
	if err == nil && !done && !finished {
		err = errors.New("llm: stream ended before the answer did")
	}
	return out, err
}
