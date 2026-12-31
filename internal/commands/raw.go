package commands

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/natikgadzhi/slack-cli/internal/api"
	"github.com/natikgadzhi/slack-cli/internal/channels"
	"github.com/natikgadzhi/slack-cli/internal/formatting"
)

// rawExport deliberately keeps the original message maps. Consumers need
// fields (including blocks and attachments) that presentation output omits.
// Complete describes API pagination, not Slack retention or search visibility.
type rawExport struct {
	Messages   []map[string]any `json:"messages"`
	Complete   bool             `json:"complete"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitempty"`
	Total      *int             `json:"total,omitempty"`
}

func validateRawFlags(cmd *cobra.Command) error {
	for _, flag := range []string{"with-pins", "download-files", "derived", "context"} {
		if cmd.Flags().Changed(flag) {
			return fmt.Errorf("--raw cannot be combined with --%s", flag)
		}
	}
	if cmd.Flags().Changed("output") {
		format, _ := cmd.Flags().GetString("output")
		if format != "json" {
			return fmt.Errorf("--raw requires JSON output")
		}
	}
	return nil
}

func runRawChannel(cmd *cobra.Command, args []string) error {
	if err := validateRawFlags(cmd); err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("limit")
	all, _ := cmd.Flags().GetBool("all")
	if !all && limit <= 0 {
		return fmt.Errorf("--limit must be positive")
	}
	client, err := setupClientOnly()
	if err != nil {
		return err
	}
	channelID, err := channels.ResolveChannel(client, args[0], nil, false)
	if err != nil {
		return fmt.Errorf("resolving channel: %w", err)
	}
	params := map[string]string{"channel": channelID}
	for flag, param := range map[string]string{"since": "oldest", "until": "latest"} {
		value, _ := cmd.Flags().GetString(flag)
		if value != "" {
			ts, err := formatting.ParseTime(value)
			if err != nil {
				return fmt.Errorf("parsing --%s: %w", flag, err)
			}
			params[param] = strconv.FormatFloat(ts, 'f', -1, 64)
		}
	}
	result, err := fetchRawMessages(client, "conversations.history", params, limit, all)
	if err != nil {
		return err
	}
	if withReplies, _ := cmd.Flags().GetBool("with-replies"); withReplies {
		for _, root := range result.Messages {
			if number(root["reply_count"]) == 0 {
				continue
			}
			ts, _ := root["ts"].(string)
			thread, err := fetchRawMessages(client, "conversations.replies", map[string]string{"channel": channelID, "ts": ts}, 0, true)
			if err != nil {
				return fmt.Errorf("fetching thread %s: %w", ts, err)
			}
			replies := make([]map[string]any, 0, len(thread.Messages))
			for _, msg := range thread.Messages {
				if msg["ts"] != ts {
					replies = append(replies, msg)
				}
			}
			root["replies"] = replies
		}
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
}

func runRawMessage(cmd *cobra.Command, args []string) error {
	if err := validateRawFlags(cmd); err != nil {
		return err
	}
	channelFlag, _ := cmd.Flags().GetString("channel")
	tsFlag, _ := cmd.Flags().GetString("ts")
	channelID, ts, err := parseMessageInput(args, channelFlag, tsFlag)
	if err != nil {
		return err
	}
	client, err := setupClientOnly()
	if err != nil {
		return err
	}
	if channelFlag != "" {
		channelID, err = channels.ResolveChannel(client, channelID, nil, false)
		if err != nil {
			return fmt.Errorf("resolving channel: %w", err)
		}
	}
	result, err := fetchRawMessages(client, "conversations.replies", map[string]string{"channel": channelID, "ts": ts}, 0, true)
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
}

// fetchRawMessages buffers the entire export before writing stdout. A later
// failed page must never look like a successful, shorter conversation.
func fetchRawMessages(client *api.Client, endpoint string, params map[string]string, limit int, all bool) (rawExport, error) {
	out := rawExport{Messages: make([]map[string]any, 0)}
	seenPages := make(map[string]bool)
	seenMessages := make(map[string]bool)
	for {
		pageSize := 200
		if !all {
			pageSize = min(pageSize, limit-len(out.Messages))
		}
		params["limit"] = strconv.Itoa(pageSize)
		page, err := client.Call(endpoint, params)
		if err != nil {
			return out, fmt.Errorf("fetching %s: %w", endpoint, err)
		}
		messages, err := rawItems(page, "messages")
		if err != nil {
			return out, fmt.Errorf("%s: %w", endpoint, err)
		}
		for _, msg := range messages {
			ts, _ := msg["ts"].(string)
			if ts == "" {
				return out, fmt.Errorf("%s returned a message without a timestamp", endpoint)
			}
			if !seenMessages[ts] {
				out.Messages = append(out.Messages, msg)
				seenMessages[ts] = true
			}
		}
		out.NextCursor = api.ExtractNextCursor(page, "next_cursor")
		out.HasMore, _ = page["has_more"].(bool)
		out.HasMore = out.HasMore || out.NextCursor != ""
		if !all && len(out.Messages) >= limit {
			out.HasMore = out.HasMore || len(out.Messages) > limit
			out.Messages = out.Messages[:limit]
			out.Complete = !out.HasMore
			return out, nil
		}
		if !out.HasMore {
			out.Complete = true
			return out, nil
		}
		var pageKey string
		if out.NextCursor != "" {
			params["cursor"] = out.NextCursor
			pageKey = "cursor:" + out.NextCursor
		} else {
			// Slack also supports time-based pagination. Some token routes
			// return has_more without a cursor; preserve exact Slack timestamps.
			if len(messages) == 0 {
				return out, fmt.Errorf("%s returned an empty page with has_more", endpoint)
			}
			boundary, _ := messages[len(messages)-1]["ts"].(string)
			key := "latest"
			if endpoint == "conversations.replies" {
				key = "oldest"
			}
			params[key] = boundary
			params["inclusive"] = "false"
			delete(params, "cursor")
			pageKey = key + ":" + boundary
		}
		if seenPages[pageKey] {
			return out, fmt.Errorf("%s pagination did not advance", endpoint)
		}
		seenPages[pageKey] = true
	}
}

func runRawSearch(cmd *cobra.Command, args []string) error {
	if err := validateRawFlags(cmd); err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("limit")
	all, _ := cmd.Flags().GetBool("all")
	if !all && limit <= 0 {
		return fmt.Errorf("--limit must be positive")
	}
	from, _ := cmd.Flags().GetString("from")
	sortFlag, _ := cmd.Flags().GetString("sort")
	queryArg := ""
	if len(args) > 0 {
		queryArg = args[0]
	}
	params := map[string]string{"query": buildSearchQuery(queryArg, from)}
	if sortParam, sortDir := resolveSearchSort(sortFlag, queryArg, from); sortParam != "" {
		params["sort"], params["sort_dir"] = sortParam, sortDir
	}
	client, err := setupClientOnly()
	if err != nil {
		return err
	}
	result, err := fetchRawSearch(client, params, limit, all)
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
}

func fetchRawSearch(client *api.Client, params map[string]string, limit int, all bool) (rawExport, error) {
	out := rawExport{Messages: make([]map[string]any, 0)}
	pageSize := 100
	if !all {
		pageSize = min(pageSize, limit)
	}
	params["count"] = strconv.Itoa(pageSize)
	seen := make(map[string]bool)
	for pageNumber := 1; pageNumber <= 100; pageNumber++ {
		params["page"] = strconv.Itoa(pageNumber)
		result, err := client.Call("search.messages", params)
		if err != nil {
			return out, fmt.Errorf("searching messages page %d: %w", pageNumber, err)
		}
		page, ok := result["messages"].(map[string]any)
		if !ok {
			return out, fmt.Errorf("search response missing messages object")
		}
		matches, err := rawItems(page, "matches")
		if err != nil {
			return out, fmt.Errorf("search response: %w", err)
		}
		totalValue, exists := page["total"]
		if !exists {
			return out, fmt.Errorf("search response missing total")
		}
		totalNumber, valid := totalValue.(float64)
		if !valid || totalNumber < 0 || float64(int(totalNumber)) != totalNumber {
			return out, fmt.Errorf("search response has an invalid total")
		}
		total := int(totalNumber)
		out.Total = &total
		added := 0
		for _, msg := range matches {
			ts, _ := msg["ts"].(string)
			channel, _ := msg["channel"].(map[string]any)
			channelID, _ := channel["id"].(string)
			if ts == "" || channelID == "" {
				return out, fmt.Errorf("search response contains a match without channel or timestamp")
			}
			key := channelID + ":" + ts
			if !seen[key] {
				out.Messages = append(out.Messages, msg)
				seen[key] = true
				added++
			}
		}
		out.HasMore = len(out.Messages) < total
		if !all && len(out.Messages) >= limit {
			out.HasMore = out.HasMore || len(out.Messages) > limit
			out.Messages = out.Messages[:limit]
			out.Complete = !out.HasMore
			return out, nil
		}
		if !out.HasMore {
			out.Complete = true
			return out, nil
		}
		if added == 0 {
			return out, fmt.Errorf("search pagination did not advance on page %d", pageNumber)
		}
		// Search exposes at most 100 pages. A successful capped export is
		// explicitly incomplete so callers can partition their query.
		if paging, ok := page["paging"].(map[string]any); ok {
			pages := number(paging["pages"])
			if pages > 0 && pageNumber >= pages {
				return out, nil
			}
		}
	}
	return out, nil
}

func rawItems(result map[string]any, key string) ([]map[string]any, error) {
	values, ok := result[key].([]any)
	if !ok {
		return nil, fmt.Errorf("missing or invalid %s array", key)
	}
	items := make([]map[string]any, 0, len(values))
	for _, value := range values {
		item, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid object in %s array", key)
		}
		items = append(items, item)
	}
	return items, nil
}

func number(value any) int {
	switch n := value.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := strconv.Atoi(n.String())
		return i
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}
