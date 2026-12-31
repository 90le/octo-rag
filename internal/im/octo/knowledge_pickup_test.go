package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOriginalPickupNativeFlow(t *testing.T) {
	input := os.Getenv("OCTO_TEST_PPTX_INPUT")
	if input == "" {
		input = filepath.Join(t.TempDir(), "deck.pptx")
		f, err := os.Create(input)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(120<<20))
		require.NoError(t, f.Close())
	}
	info, err := os.Stat(input)
	require.NoError(t, err)
	require.GreaterOrEqual(t, info.Size(), int64(120<<20))
	for _, tc := range []struct {
		name, question string
		large, link    bool
	}{
		{"large", "请把汽车方案.pptx原件发到本群", true, true},
		{"mandatory", "请把汽车方案.pptx原件必须以附件发到本群", true, false},
		{"unsupported", "请把汽车方案.pptx原件发到本群", false, true},
		{"tenant", "请把汽车方案.pptx原件发到本群", true, true},
		{"unmapped", "请把汽车方案.pptx原件发到本群", false, true},
		{"other-account", "请把汽车方案.pptx原件发到本群", false, true},
		{"incomplete", "请把汽车方案.pptx原件发到本群", false, false},
		{"invalid", "请把汽车方案.pptx原件发到本群", false, false},
		{"no-link", "请把汽车方案.pptx原件发到本群，不要取件链接", false, false},
		{"unsupported-required", "请把汽车方案.pptx原件只用附件发到本群", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FRONTEND_BASE_URL", "https://example.invalid/base")
			t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", `[{"tenant_id":1,"account_id":"account","channel_id":"channel","uid":"user","user_id":"web-u"},{"tenant_id":1,"account_id":"account","channel_id":"channel","uid":"peer","user_id":"web-p"}]`)
			tenantMode := tc.name == "tenant" || tc.name == "unmapped" || tc.name == "other-account"
			switch tc.name {
			case "invalid":
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", "[")
			case "tenant":
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", "")
			case "other-account":
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", `[{"tenant_id":1,"account_id":"other","channel_id":"channel","uid":"user","user_id":"web-u"}]`)
			case "incomplete":
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", `[{"tenant_id":1,"account_id":"account","channel_id":"channel","uid":"user","user_id":"web-u"}]`)
			case "unmapped":
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", "[]")
			}
			files := filesvc.NewLocalFileService(t.TempDir(), "")
			docs := &originalSourceFixture{data: []byte("small original")}
			if tc.large {
				docs.file = input
			}
			model := &originalEntryModel{teamModel: &teamModel{}}
			b := newTeamBot(t, teamScenario{mode: "off", originals: true, chatOverride: model, index: &historyGateIndex{}, documents: docs, files: files})
			b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
			seedOriginalRelease(t, b, docs)
			db := b.adapter.db
			for _, u := range []string{"web-u", "web-p", "web-third", "system-1"} {
				require.NoError(t, db.Exec("INSERT INTO users(id,username,email,password_hash,tenant_id) VALUES (?,?,?,'',1)", u, u, u+"@example.invalid").Error)
				require.NoError(t, db.Exec("INSERT INTO tenant_members(user_id,tenant_id) VALUES (?,1)", u).Error)
			}
			var presign, uploads atomic.Int32
			b.adapter.api.http.Transport = fileRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/bot/upload/presigned" {
					presign.Add(1)
					return fileResponse(400, map[string]any{"error": map[string]string{"code": "err.server.bot_api.file_type_unsupported"}}), nil
				}
				if req.Method == http.MethodPut {
					uploads.Add(1)
					return nil, fmt.Errorf("unexpected upload")
				}
				return b.platform.RoundTrip(req)
			})
			b.input("403", "user", tc.question, true)
			b.await("native pickup", func() bool { return b.inputState("403") == "delivered" })
			require.True(t, model.selected.Load())
			require.Zero(t, uploads.Load())
			if tc.large {
				require.Zero(t, presign.Load())
			} else {
				require.Equal(t, int32(1), presign.Load())
			}
			var ids []string
			for _, frame := range b.platform.snapshot() {
				require.NotEqual(t, 8, frame.Payload.Type)
				if _, id, ok := strings.Cut(frame.Payload.Content, "https://example.invalid/base/platform/original-pickup/"); ok {
					require.Equal(t, "group", frame.Channel)
					require.Len(t, id, 36)
					ids = append(ids, id)
				}
			}
			if !tc.link {
				require.Empty(t, ids)
				return
			}
			require.Len(t, ids, 1)
			id := ids[0]
			web := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
			web = types.WithPrincipalAuthSource(web, types.AuthSourceWeb)
			ctx := context.WithValue(web, types.UserIDContextKey, "web-u")
			for _, source := range []string{types.AuthSourceAPITenantKey, types.AuthSourceEmbed, types.AuthSourceIM, types.AuthSourceInternal} {
				_, err := b.bridge.OpenOriginalPickup(types.WithPrincipalAuthSource(ctx, source), id)
				require.Error(t, err)
			}
			_, err := b.bridge.OpenOriginalPickup(context.WithValue(web, types.UserIDContextKey, "outsider"), id)
			require.Error(t, err)
			_, err = b.bridge.OpenOriginalPickup(context.WithValue(web, types.UserIDContextKey, "system-1"), id)
			require.Error(t, err)
			_, err = b.bridge.OpenOriginalPickup(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{}), id)
			require.Error(t, err)
			if tenantMode {
				var n int64
				require.NoError(t, db.Table("octo_original_pickup_users").Where("pickup_id=?", id).Count(&n).Error)
				require.Zero(t, n)
			}
			third, err := b.bridge.OpenOriginalPickup(context.WithValue(web, types.UserIDContextKey, "web-third"), id)
			if tenantMode {
				require.NoError(t, err)
				require.Equal(t, "pending", third.PickupState)
			} else {
				require.Error(t, err)
			}
			p, err := b.bridge.OpenOriginalPickup(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "sent", p.DeliveryState)
			require.Error(t, p.Check(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{})))
			require.Equal(t, "pending", p.PickupState)
			require.Error(t, p.Confirm(ctx, p.SHA256))
			f, done, err := p.Stage(ctx)
			require.NoError(t, err)
			defer done()
			digest := sha256.New()
			require.NoError(t, p.Stream(ctx, digest, f, 0, p.Size/2))
			p, err = b.bridge.OpenOriginalPickup(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "partial", p.PickupState)
			require.NoError(t, p.Stream(ctx, digest, f, p.Size/2, p.Size))
			require.Equal(t, p.SHA256, hex.EncodeToString(digest.Sum(nil)))
			p, err = b.bridge.OpenOriginalPickup(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "streamed", p.PickupState)
			require.Error(t, p.Confirm(ctx, "wrong digest"))
			require.NoError(t, p.Confirm(ctx, p.SHA256))
			p, err = b.bridge.OpenOriginalPickup(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "confirmed", p.PickupState)
			peer, err := b.bridge.OpenOriginalPickup(context.WithValue(web, types.UserIDContextKey, "web-p"), id)
			require.NoError(t, err)
			require.Equal(t, "pending", peer.PickupState)
			testInterruptedOriginal(context.WithValue(web, types.UserIDContextKey, "web-p"), t, b, id, peer, tc.large)
			bindings := os.Getenv("OCTO_ORIGINAL_PICKUP_IDENTITIES")
			if tenantMode {
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", `[{"tenant_id":1,"account_id":"account","channel_id":"channel","uid":"peer","user_id":"web-p"}]`)
			} else {
				t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", strings.ReplaceAll(bindings, "web-p", "web-u"))
			}
			require.Error(t, p.Check(ctx))
			_, err = b.bridge.OpenOriginalPickup(ctx, id)
			require.Error(t, err)
			t.Setenv("OCTO_ORIGINAL_PICKUP_IDENTITIES", bindings)
			_, err = b.bridge.OpenOriginalPickup(context.WithValue(ctx, types.TenantIDContextKey, uint64(2)), id)
			require.Error(t, err)
			require.NoError(t, db.Exec("UPDATE tenant_members SET status='suspended' WHERE user_id='web-u'").Error)
			_, err = b.bridge.OpenOriginalPickup(ctx, id)
			require.Error(t, err)
			require.NoError(t, db.Exec("UPDATE tenant_members SET status='active' WHERE user_id='web-u'").Error)
			if tc.large {
				sink := &revokingWriter{Writer: io.Discard, revoke: func() {
					require.NoError(t, db.Exec("DELETE FROM octo_scope_bindings WHERE tenant_id=1 AND scope_id='scope' AND knowledge_base_id='kb'").Error)
				}}
				require.Error(t, p.Stream(ctx, sink, f, 0, p.Size))
				require.Positive(t, sink.n)
				require.Less(t, sink.n, p.Size)
			} else {
				require.NoError(t, db.Exec("UPDATE octo_original_pickups SET expires_at=?", time.Now().Add(-time.Hour)).Error)
			}
			_, err = b.bridge.OpenOriginalPickup(ctx, id)
			require.Error(t, err)
		})
	}
}

type revokingWriter struct {
	io.Writer
	n      int64
	revoke func()
}

func (w *revokingWriter) Write(b []byte) (int, error) {
	if w.n == 0 {
		w.revoke()
	}
	n, err := w.Writer.Write(b)
	w.n += int64(n)
	return n, err
}

// A broken socket can return after the browser's resumed request has completed.
type interruptedOriginalWriter struct {
	io.Writer
	wrote   chan int64
	release chan struct{}
}

func (w interruptedOriginalWriter) Write(b []byte) (int, error) {
	n, _ := w.Writer.Write(b[:len(b)/2])
	w.wrote <- int64(n)
	<-w.release
	return n, io.ErrClosedPipe
}

func testInterruptedOriginal(ctx context.Context, t *testing.T, b *teamBot, id string, p *im.OriginalPickup, tailFirst bool) {
	t.Helper()
	f, done, err := p.Stage(ctx)
	require.NoError(t, err)
	defer done()
	digest := sha256.New()
	broken := interruptedOriginalWriter{Writer: digest, wrote: make(chan int64, 1), release: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- p.Stream(ctx, broken, f, 0, p.Size) }()
	defer func() {
		if broken.release != nil {
			close(broken.release)
		}
	}()
	var n int64
	select {
	case n = <-broken.wrote:
	case err := <-result:
		t.Fatalf("no prefix delivered: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("awaiting first chunk")
	}
	finish := func() { close(broken.release); broken.release = nil; require.Error(t, <-result) }
	if !tailFirst {
		finish()
	}
	resume, err := b.bridge.OpenOriginalPickup(ctx, id)
	require.NoError(t, err)
	require.ErrorIs(t, resume.Confirm(ctx, p.SHA256), im.ErrPickupPending)
	f2, clean, err := resume.Stage(ctx)
	require.NoError(t, err)
	defer clean()
	require.NoError(t, resume.Stream(ctx, digest, f2, n, p.Size))
	require.Equal(t, p.SHA256, hex.EncodeToString(digest.Sum(nil)))
	if tailFirst {
		earlier, e := b.bridge.OpenOriginalPickup(ctx, id)
		require.NoError(t, e)
		require.Equal(t, "partial", earlier.PickupState)
		require.ErrorIs(t, earlier.Confirm(ctx, p.SHA256), im.ErrPickupPending)
		finish()
	}
	complete, err := b.bridge.OpenOriginalPickup(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "streamed", complete.PickupState)
	require.NoError(t, complete.Confirm(ctx, p.SHA256))
}
