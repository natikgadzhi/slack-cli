package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/natikgadzhi/slack-cli/internal/api"
)

func rawServer(t *testing.T, handler func(http.ResponseWriter, *http.Request)) (*api.Client, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return api.NewClient("xoxc-test", "xoxd-test", api.WithBaseURL(server.URL)), server
}

func writeRawJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func TestRawHistoryOverThousandMessages(t *testing.T) {
	calls := 0
	client, _ := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		start, _ := strconv.Atoi(r.FormValue("cursor"))
		count, _ := strconv.Atoi(r.FormValue("limit"))
		end := min(start+count, 1003)
		messages := make([]map[string]any, 0, end-start)
		for i := start; i < end; i++ {
			messages = append(messages, map[string]any{"ts": fmt.Sprintf("%d.000001", 2000-i), "user": "U123", "text": "<https://example.test/spec|RFC>", "blocks": []any{map[string]any{"type": "section"}}, "attachments": []any{map[string]any{"title": "RFC"}}})
		}
		cursor := ""
		if end < 1003 {
			cursor = strconv.Itoa(end)
		}
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": messages, "has_more": end < 1003, "response_metadata": map[string]any{"next_cursor": cursor}})
	})
	out, err := fetchRawMessages(client, "conversations.history", map[string]string{"channel": "C12345678"}, 50, true)
	if err != nil || !out.Complete || out.HasMore || len(out.Messages) != 1003 || calls != 6 {
		t.Fatalf("len=%d complete=%v more=%v calls=%d err=%v", len(out.Messages), out.Complete, out.HasMore, calls, err)
	}
	msg := out.Messages[0]
	if msg["user"] != "U123" || msg["text"] != "<https://example.test/spec|RFC>" || msg["blocks"] == nil || msg["attachments"] == nil {
		t.Fatalf("raw fields changed: %#v", msg)
	}
}

func TestRawHistoryCapIsExplicitlyIncomplete(t *testing.T) {
	client, _ := rawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "10.000001"}}, "has_more": true, "response_metadata": map[string]any{"next_cursor": "next"}})
	})
	out, err := fetchRawMessages(client, "conversations.history", map[string]string{}, 1, false)
	if err != nil || out.Complete || !out.HasMore || out.NextCursor != "next" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestRawThreadOverTwoHundredReplies(t *testing.T) {
	calls := 0
	client, _ := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		start, _ := strconv.Atoi(r.FormValue("cursor"))
		end := min(start+200, 452)
		messages := make([]map[string]any, 0, end-start)
		for i := start; i < end; i++ {
			messages = append(messages, map[string]any{"ts": fmt.Sprintf("1000.%06d", i), "thread_ts": "1000.000000"})
		}
		cursor := ""
		if end < 452 {
			cursor = strconv.Itoa(end)
		}
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": messages, "has_more": end < 452, "response_metadata": map[string]any{"next_cursor": cursor}})
	})
	out, err := fetchRawMessages(client, "conversations.replies", map[string]string{"ts": "1000.000000"}, 0, true)
	if err != nil || !out.Complete || len(out.Messages) != 452 || calls != 3 {
		t.Fatalf("len=%d complete=%v calls=%d err=%v", len(out.Messages), out.Complete, calls, err)
	}
}

func TestRawHistoryTimePagination(t *testing.T) {
	calls := 0
	client, _ := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "1000.123456"}}, "has_more": true})
			return
		}
		if r.FormValue("latest") != "1000.123456" || r.FormValue("oldest") != "900" || r.FormValue("inclusive") != "false" {
			t.Errorf("time bounds lost: %v", r.Form)
		}
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "999.123456"}}, "has_more": false})
	})
	out, err := fetchRawMessages(client, "conversations.history", map[string]string{"oldest": "900"}, 0, true)
	if err != nil || !out.Complete || len(out.Messages) != 2 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestRawRejectsRepeatedCursorAndMalformedMessages(t *testing.T) {
	for _, tc := range []struct {
		name, response, wantErr string
	}{
		{"repeated cursor", `{"ok":true,"messages":[{"ts":"1.000000"}],"has_more":true,"response_metadata":{"next_cursor":"same"}}`, "did not advance"},
		{"missing array", `{"ok":true,"has_more":false}`, "invalid messages"},
		{"missing timestamp", `{"ok":true,"messages":[{"text":"hello"}]}`, "without a timestamp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := rawServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, tc.response) })
			out, err := fetchRawMessages(client, "conversations.history", map[string]string{}, 0, true)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || out.Complete {
				t.Fatalf("out=%+v err=%v", out, err)
			}
		})
	}
}

func TestRawSearchPaginatesAndPreservesMetadata(t *testing.T) {
	calls := 0
	client, _ := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		page, _ := strconv.Atoi(r.FormValue("page"))
		if r.FormValue("count") != "100" {
			t.Errorf("count=%s", r.FormValue("count"))
		}
		matches := []map[string]any{}
		for i := (page - 1) * 100; i < min(page*100, 251); i++ {
			matches = append(matches, map[string]any{"ts": fmt.Sprintf("%d.000000", i), "thread_ts": "1.000000", "channel": map[string]any{"id": "C12345678", "name": "announcements"}, "permalink": "https://team.slack.com/thread", "blocks": []any{map[string]any{"type": "section"}}})
		}
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": map[string]any{"matches": matches, "total": 251, "paging": map[string]any{"pages": 3}}})
	})
	out, err := fetchRawSearch(client, map[string]string{"query": "in:C12345678"}, 20, true)
	if err != nil || !out.Complete || len(out.Messages) != 251 || calls != 3 || out.Total == nil || *out.Total != 251 {
		t.Fatalf("len=%d complete=%v calls=%d err=%v", len(out.Messages), out.Complete, calls, err)
	}
	msg := out.Messages[250]
	if msg["thread_ts"] != "1.000000" || msg["permalink"] == nil || msg["blocks"] == nil || msg["channel"].(map[string]any)["id"] != "C12345678" {
		t.Fatalf("metadata lost: %#v", msg)
	}
}

func TestRawSearchAPICapIsIncomplete(t *testing.T) {
	calls := 0
	client, _ := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": map[string]any{"matches": []any{map[string]any{"ts": r.FormValue("page"), "channel": map[string]any{"id": "C12345678"}}}, "total": 101}})
	})
	out, err := fetchRawSearch(client, map[string]string{}, 0, true)
	if err != nil || out.Complete || !out.HasMore || calls != 100 || len(out.Messages) != 100 {
		t.Fatalf("len=%d complete=%v more=%v calls=%d err=%v", len(out.Messages), out.Complete, out.HasMore, calls, err)
	}
}

func rawChannelTestCommand() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Flags().Bool("all", true, "")
	cmd.Flags().Bool("with-replies", false, "")
	cmd.Flags().Int("limit", 50, "")
	cmd.Flags().String("since", "", "")
	cmd.Flags().String("until", "", "")
	return cmd
}

func TestRawCommandFailureWritesNoPartialJSON(t *testing.T) {
	_, server := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("cursor") == "next" {
			writeRawJSON(t, w, map[string]any{"ok": false, "error": "internal_error"})
			return
		}
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "1.000000"}}, "has_more": true, "response_metadata": map[string]any{"next_cursor": "next"}})
	})
	t.Setenv("SLACK_BASE_URL", server.URL)
	t.Setenv("SLACK_XOXC", "xoxc-test")
	t.Setenv("SLACK_XOXD", "xoxd-test")
	cmd := rawChannelTestCommand()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	err := runRawChannel(cmd, []string{"C12345678"})
	if err == nil || stdout.Len() != 0 {
		t.Fatalf("stdout=%s err=%v", stdout.String(), err)
	}
}

func TestRawChannelExpandsThreadsWithoutResolver(t *testing.T) {
	_, server := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/conversations.history":
			writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "1.000000", "user": "U123", "reply_count": 1, "latest_reply": "2.000000", "text": ""}}})
		case "/conversations.replies":
			writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "1.000000"}, map[string]any{"ts": "2.000000", "thread_ts": "1.000000", "attachments": []any{map[string]any{"title": "RFC", "title_link": "https://example.test/spec"}}}}})
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
		}
	})
	t.Setenv("SLACK_BASE_URL", server.URL)
	t.Setenv("SLACK_XOXC", "xoxc-test")
	t.Setenv("SLACK_XOXD", "xoxd-test")
	cmd := rawChannelTestCommand()
	_ = cmd.Flags().Set("with-replies", "true")
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	if err := runRawChannel(cmd, []string{"C12345678"}); err != nil {
		t.Fatal(err)
	}
	var out rawExport
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	root := out.Messages[0]
	if !out.Complete || root["user"] != "U123" || root["latest_reply"] != "2.000000" || len(root["replies"].([]any)) != 1 {
		t.Fatalf("out=%+v", out)
	}
}

func TestRawThreadFailureWritesNoPartialJSON(t *testing.T) {
	_, server := rawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/conversations.replies" {
			writeRawJSON(t, w, map[string]any{"ok": false, "error": "thread_not_found"})
			return
		}
		writeRawJSON(t, w, map[string]any{"ok": true, "messages": []any{map[string]any{"ts": "1.000000", "reply_count": 2}}})
	})
	t.Setenv("SLACK_BASE_URL", server.URL)
	t.Setenv("SLACK_XOXC", "xoxc-test")
	t.Setenv("SLACK_XOXD", "xoxd-test")
	cmd := rawChannelTestCommand()
	_ = cmd.Flags().Set("with-replies", "true")
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	err := runRawChannel(cmd, []string{"C12345678"})
	if err == nil || stdout.Len() != 0 {
		t.Fatalf("stdout=%s err=%v", stdout.String(), err)
	}
}
