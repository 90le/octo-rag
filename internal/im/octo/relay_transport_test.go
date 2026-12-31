package octo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/im"
)

const (
	testRelayGroup   = "0123456789abcdef0123456789abcdef"
	testRelayChild   = "1234567890123456"
	testRelayChannel = testRelayGroup + "____" + testRelayChild
)

func newRelayTransportTest(t *testing.T, h http.HandlerFunc) *Adapter {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Adapter{uid: "source_bot", api: &apiClient{base: s.URL, http: s.Client()}}
}

func TestRelayWritesRejectBlockedTaskGate(t *testing.T) {
	t.Parallel()
	var posts atomic.Int64
	a := newRelayTransportTest(t, func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	ctx := agenttools.WithSideEffectGuard(context.Background(), func(context.Context) error {
		return im.ErrScopeDenied
	})
	if _, err := a.CreateRelayThread(ctx, testRelayGroup, "blocked"); !errors.Is(err, im.ErrScopeDenied) {
		t.Fatalf("CreateRelayThread bypassed the task gate: %v", err)
	}
	if _, err := a.SendRelayQuestion(ctx, testRelayGroup, testRelayChild, "expert_bot", "ask"); !errors.Is(err, im.ErrScopeDenied) {
		t.Fatalf("SendRelayQuestion bypassed the task gate: %v", err)
	}
	if posts.Load() != 0 {
		t.Fatalf("blocked relay wrote %d POST requests", posts.Load())
	}
}

func TestRelayTransportThread(t *testing.T) {
	t.Parallel()
	a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		p := "/v1/bot/groups/" + testRelayGroup + "/threads"
		status := 1
		switch {
		case r.Method == http.MethodPost && r.URL.Path == p:
			var b map[string]string
			if json.NewDecoder(r.Body).Decode(&b) != nil || len(b) != 1 || !strings.HasPrefix(b["name"], "知识转询-") || strings.Contains(b["name"], "private") {
				t.Error("expected only an opaque title")
			}
		case r.Method == http.MethodGet && r.URL.Path == p+"/"+testRelayChild:
			status = 2
		default:
			t.Error("wrong thread route")
		}
		writeRelayFixture(t, w, `{"data":{"group_no":"%s","short_id":"%s","channel_id":"%s","channel_type":5,"creator_uid":"source_bot","status":%d}}`, testRelayGroup, testRelayChild, testRelayChannel, status)
	})
	ctx := context.Background()
	info, err := a.CreateRelayThread(ctx, testRelayGroup, "private")
	if err != nil || !info.Writable || info.Archived || info.GroupID != testRelayGroup || info.SubareaID != testRelayChild {
		t.Fatalf("thread: %+v %v", info, err)
	}
	info, err = a.InspectRelayThread(ctx, testRelayGroup, testRelayChild)
	if err != nil || info.Writable || !info.Archived {
		t.Fatalf("archive: %+v %v", info, err)
	}
}

func TestRelayTransportThreadMismatch(t *testing.T) {
	t.Parallel()
	base := fmt.Sprintf(`{"group_no":"%s","short_id":"%s","channel_id":"%s","channel_type":5,"creator_uid":"source_bot","status":1}`, testRelayGroup, testRelayChild, testRelayChannel)
	for _, item := range []string{
		strings.Replace(base, testRelayGroup, strings.Repeat("a", 32), 1),
		strings.Replace(base, testRelayChannel, "other", 1),
		strings.Replace(base, "source_bot", "other_bot", 1),
		strings.Replace(base, `"channel_type":5`, `"channel_type":2`, 1),
		strings.Replace(base, `"status":1`, `"status":3`, 1),
	} {
		a := newRelayTransportTest(t, func(w http.ResponseWriter, _ *http.Request) {
			writeRelayFixture(t, w, "%s", item)
		})
		ctx := context.Background()
		if _, err := a.InspectRelayThread(ctx, testRelayGroup, testRelayChild); err == nil {
			t.Fatal("trusted mismatched thread")
		}
		if _, err := a.CreateRelayThread(ctx, testRelayGroup, "reserve"); !errors.Is(err, ErrRelayWriteUnknown) {
			t.Fatal("accepted mismatched create receipt")
		}
	}
}

func TestRelayTransportSendAndSync(t *testing.T) {
	t.Parallel()
	a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&b) != nil || b["channel_id"] != testRelayChannel || b["channel_type"] != float64(5) {
			t.Error("wrong thread")
		}
		switch r.URL.Path {
		case "/v1/bot/sendMessage":
			payload, _ := json.Marshal(b["payload"])
			if len(b) != 3 || string(payload) != `{"content":"@expert_bot ask","mention":{"entities":[{"length":11,"offset":0,"uid":"expert_bot"}],"uids":["expert_bot"]},"type":1}` {
				t.Errorf("unexpected mention: %s", payload)
			}
			writeRelayFixture(t, w, "%s", `{"message_id":9007199254740993,"message_seq":42}`)
		case "/v1/bot/messages/sync":
			if b["start_message_seq"] != float64(43) || b["pull_mode"] != float64(1) || b["limit"] != float64(25) {
				t.Error("wrong cursor")
			}
			payload := base64.StdEncoding.EncodeToString([]byte(`{"type":1,"content":"answer","reply":{"message_id":"9007199254740993"}}`))
			writeRelayFixture(t, w, `{"messages":[
				{"channel_id":"%s","channel_type":5,"message_id":52,"message_seq":44,"from_uid":"expert_bot","payload":"%s"},
				{"channel_id":"%s","channel_type":5,"message_id":"51","message_seq":43,"from_uid":"other_bot","payload":{"type":14,"plain":"other"}}
			]}`, testRelayChannel, payload, testRelayChannel)
		default:
			t.Error("unknown route")
		}
	})
	ctx := context.Background()
	receipt, err := a.SendRelayQuestion(ctx, testRelayGroup, testRelayChild, "expert_bot", "ask")
	if err != nil || receipt.ID != "9007199254740993" || receipt.Seq != 42 {
		t.Fatalf("send: %+v %v", receipt, err)
	}
	page, err := a.ReadRelayPage(ctx, testRelayGroup, testRelayChild, receipt.Seq)
	if err != nil || len(page) != 2 || page[0].Seq != 43 || page[0].Text != "other" || page[1].QuoteID != receipt.ID ||
		page[1].Text != "answer" || page[1].SenderID != "expert_bot" || page[1].ID != "52" {
		t.Fatalf("page: %+v %v", page, err)
	}
}

func TestRelayTransportNoWriteRetry(t *testing.T) {
	t.Parallel()
	for _, status := range []int{200, 403, 503} {
		var writes atomic.Int32
		a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writes.Add(1)
			}
			w.WriteHeader(status)
			writeRelayFixture(t, w, "%s", `{"message_id":1,"error":"private detail"}`)
		})
		a.setReadBackoffsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})
		ctx := context.Background()
		_, createErr := a.CreateRelayThread(ctx, testRelayGroup, "reserve")
		_, sendErr := a.SendRelayQuestion(ctx, testRelayGroup, testRelayChild, "expert_bot", "ask")
		for _, err := range []error{createErr, sendErr} {
			if !errors.Is(err, ErrRelayWriteUnknown) || strings.Contains(err.Error(), "private") {
				t.Fatalf("expected unknown receipt: %v", err)
			}
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		_, _ = a.SendRelayQuestion(cancelled, testRelayGroup, testRelayChild, "expert_bot", "ask")
		_, _ = a.CreateRelayThread(cancelled, testRelayGroup, "reserve")
		_, _ = a.CreateRelayThread(ctx, "../", "reserve")
		_, _ = a.SendRelayQuestion(ctx, testRelayGroup, "", "expert_bot", "ask")
		_, _ = a.SendRelayQuestion(ctx, testRelayGroup, testRelayChild, "source_bot", "ask")
		_, _ = a.SendRelayQuestion(ctx, testRelayGroup, testRelayChild, "all", "ask")
		if writes.Load() != 2 {
			t.Fatalf("unexpected writes: %d", writes.Load())
		}
	}
}

func TestRelayTransportRejectsMixedOrMissingHistory(t *testing.T) {
	t.Parallel()
	entry := `{"channel_id":"` + testRelayChannel + `","channel_type":5,"message_id":1,"message_seq":1,"from_uid":"expert_bot","payload":{"type":1,"content":"a"}}`
	for _, item := range []string{
		strings.Replace(entry, testRelayChannel, "other", 1),
		strings.Replace(entry, `"payload":`, `"is_deleted":1,"payload":`, 1),
		entry + "," + entry,
		entry + "," + strings.Replace(entry, `"message_seq":1`, `"message_seq":2`, 1),
	} {
		a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"start_message_seq":1`) {
				t.Error("cursor zero must read from seq 1")
			}
			writeRelayFixture(t, w, `{"messages":[%s]}`, item)
		})
		if got, err := a.ReadRelayPage(context.Background(), testRelayGroup, testRelayChild, 0); err == nil || len(got) != 0 {
			t.Fatal("accepted incomplete history")
		}
	}
}

func writeRelayFixture(t *testing.T, w http.ResponseWriter, format string, args ...any) {
	t.Helper()
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		t.Errorf("writing mock IM response: %v", err)
	}
}

func TestRelayRecoverSequenceByNativeIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change, replace, seq string
		ok                         bool
	}{
		{"zero", "", "", "0", true},
		{"absent", "", "", "", true},
		{"null", "", "", "null", true},
		{"string", "", "", `"1"`, true},
		{"sender", "source_bot", "another_bot", "0", false},
		{"target", "expert_bot", "wrong_bot", "0", false},
		{"text", "ask", "other", "0", false},
		{"id", "9007199254740993", "9007199254740994", "0", false},
		{"missing mention", "uids", "ignored", "0", false},
		{"invalid", "", "", "-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, reads atomic.Int32
			a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/bot/sendMessage":
					writes.Add(1)
					field := ""
					if tc.seq != "" {
						field = `,"message_seq":` + tc.seq
					}
					writeRelayFixture(t, w, `{"message_id":9007199254740993%s}`, field)
				case "/v1/bot/messages/sync":
					reads.Add(1)
					raw := `{"messages":[{"channel_type":5,"channel_id":"` + testRelayChannel + `","message_id":"9007199254740993","message_seq":1,"from_uid":"source_bot","payload":{"type":1,"content":"@expert_bot ask","mention":{"uids":["expert_bot"]}}}]}`
					if tc.change != "" {
						raw = strings.ReplaceAll(raw, tc.change, tc.replace)
					}
					writeRelayFixture(t, w, "%s", raw)
				default:
					t.Error("unexpected operation")
					w.WriteHeader(400)
				}
			})
			a.setRelaySeqBackoffsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})
			receipt, err := a.SendRelayQuestion(t.Context(), testRelayGroup, testRelayChild, "expert_bot", "ask")
			if writes.Load() != 1 || reads.Load() > 4 {
				t.Fatal("unexpected repeat")
			}
			if tc.ok {
				if err != nil || receipt.ID != "9007199254740993" || receipt.Seq != 1 {
					t.Fatalf("receipt mismatch: %+v %v", receipt, err)
				}
			} else if !errors.Is(err, ErrRelayWriteUnknown) {
				t.Fatal("uncertain delivery accepted")
			}
		})
	}
}
