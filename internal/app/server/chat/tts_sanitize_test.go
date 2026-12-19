package chat

import "testing"

func TestSanitizeTTSResponseText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "complete tool call block",
			in:   `现在帮您查一下广州的天气。<tool_call>{"name":"self_get_device_status","arguments":{}}</tool_call>`,
			want: `现在帮您查一下广州的天气。`,
		},
		{
			name: "orphan closing tag with dangling brace",
			in:   `现在帮您查一下广州的天气。}</tool_call>`,
			want: `现在帮您查一下广州的天气。`,
		},
		{
			name: "tag in the middle",
			in:   `你好<tool_call>{"a":1}</tool_call>，再见`,
			want: `你好，再见`,
		},
		{
			name: "normal text",
			in:   `今天天气不错，出去走走吧。`,
			want: `今天天气不错，出去走走吧。`,
		},
		{
			name: "normal braces without tag",
			in:   `代码里写 {"a":1}`,
			want: `代码里写 {"a":1}`,
		},
		{
			name: "leading emoji",
			in:   `😊 有什么可以帮到你的吗？`,
			want: ` 有什么可以帮到你的吗？`,
		},
		{
			name: "emoji in the middle and zwj sequence",
			in:   `好主意👍咱们周末去👨‍👩‍👧爬山！`,
			want: `好主意咱们周末去爬山！`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeTTSResponseText(tt.in); got != tt.want {
				t.Fatalf("sanitizeTTSResponseText() = %q, want %q", got, tt.want)
			}
		})
	}
}
