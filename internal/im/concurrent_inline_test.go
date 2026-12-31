package im

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type concurrentInlineAdapter struct {
	*lifecycleTestAdapter
	items      []*IncomingMessage
	downloadFn func(ctx context.Context, msg *IncomingMessage) (io.ReadCloser, string, error)
}

func (a *concurrentInlineAdapter) InlineImages(*IncomingMessage) ([]*IncomingMessage, error) {
	return a.items, nil
}

func (a *concurrentInlineAdapter) DownloadFile(ctx context.Context, msg *IncomingMessage) (io.ReadCloser, string, error) {
	return a.downloadFn(ctx, msg)
}

func minimalTestJPEG(tag byte) []byte {
	return []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, tag}
}

func TestPrepareIMAttachmentsConcurrentFourImagesPreservesOrderAndConcurrency(t *testing.T) {
	t.Parallel()
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	allStarted := make(chan struct{})
	var startedCount atomic.Int32
	var once sync.Once

	adapter := &concurrentInlineAdapter{
		lifecycleTestAdapter: &lifecycleTestAdapter{},
		items: []*IncomingMessage{
			{MessageType: MessageTypeImage, FileKey: "img1", FileName: "1.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "img2", FileName: "2.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "img3", FileName: "3.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "img4", FileName: "4.jpg", FileSize: 12},
		},
		downloadFn: func(ctx context.Context, msg *IncomingMessage) (io.ReadCloser, string, error) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if startedCount.Add(1) == 4 {
				once.Do(func() { close(allStarted) })
			}
			select {
			case <-allStarted:
			case <-time.After(2 * time.Second):
				return nil, "", errors.New("downloads did not run concurrently")
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
			tag := msg.FileKey[len(msg.FileKey)-1]
			return io.NopCloser(bytes.NewReader(minimalTestJPEG(tag))), msg.FileName, nil
		},
	}

	msg := &IncomingMessage{Platform: "octo", MessageType: MessageTypeText, Content: "分析这四张图"}
	attachments, imageURLs, downloaded, err := (&Service{}).prepareIMAttachments(context.Background(), msg, adapter)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if downloaded != nil {
		t.Fatal("inline images must not trigger standalone KB download")
	}
	if len(attachments) != 4 || len(imageURLs) != 4 {
		t.Fatalf("got attachments=%d images=%d, want 4", len(attachments), len(imageURLs))
	}
	if maxInFlight.Load() != 4 {
		t.Fatalf("expected bounded concurrency of 4, observed maxInFlight=%d", maxInFlight.Load())
	}
	for i, want := range []string{"1.jpg", "2.jpg", "3.jpg", "4.jpg"} {
		if attachments[i].FileName != want {
			t.Fatalf("order mismatch at %d: got %s, want %s", i, attachments[i].FileName, want)
		}
	}
	if msg.InlineImageNotice != "" {
		t.Fatalf("unexpected partial failure notice: %q", msg.InlineImageNotice)
	}
}

func TestPrepareIMAttachmentsConcurrentPartialFailureReportsHonestly(t *testing.T) {
	t.Parallel()
	adapter := &concurrentInlineAdapter{
		lifecycleTestAdapter: &lifecycleTestAdapter{},
		items: []*IncomingMessage{
			{MessageType: MessageTypeImage, FileKey: "ok1", FileName: "good1.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "fail1", FileName: "missing.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "ok2", FileName: "good2.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "big", FileName: "huge.jpg", FileSize: maxIMVisionAttachmentBytes + 1},
		},
		downloadFn: func(_ context.Context, msg *IncomingMessage) (io.ReadCloser, string, error) {
			if msg.FileKey == "fail1" {
				return nil, "", errors.New("cdn internal 502 secret-host.local")
			}
			return io.NopCloser(bytes.NewReader(minimalTestJPEG('A'))), msg.FileName, nil
		},
	}

	msg := &IncomingMessage{Platform: "octo", MessageType: MessageTypeText, Content: "看这几张图"}
	attachments, imageURLs, _, err := (&Service{}).prepareIMAttachments(context.Background(), msg, adapter)
	if err != nil {
		t.Fatalf("partial success should not abort turn: %v", err)
	}
	if len(attachments) != 2 || len(imageURLs) != 2 {
		t.Fatalf("got attachments=%d images=%d, want 2", len(attachments), len(imageURLs))
	}
	if attachments[0].FileName != "good1.jpg" || attachments[1].FileName != "good2.jpg" {
		t.Fatalf("unexpected surviving attachments: %+v", attachments)
	}
	if !strings.Contains(msg.InlineImageNotice, "共包含 4 张图片") ||
		!strings.Contains(msg.InlineImageNotice, "成功读取 2 张") ||
		!strings.Contains(msg.InlineImageNotice, "missing.jpg") ||
		!strings.Contains(msg.InlineImageNotice, "huge.jpg") ||
		strings.Contains(msg.InlineImageNotice, "secret-host.local") {
		t.Fatalf("partial failure notice must be honest and leak-free: %q", msg.InlineImageNotice)
	}
}

func TestPrepareIMAttachmentsConcurrentAbortsOnScopeDenied(t *testing.T) {
	t.Parallel()
	adapter := &concurrentInlineAdapter{
		lifecycleTestAdapter: &lifecycleTestAdapter{},
		items: []*IncomingMessage{
			{MessageType: MessageTypeImage, FileKey: "ok1", FileName: "good.jpg", FileSize: 12},
			{MessageType: MessageTypeImage, FileKey: "denied", FileName: "denied.jpg", FileSize: 12},
		},
		downloadFn: func(_ context.Context, msg *IncomingMessage) (io.ReadCloser, string, error) {
			if msg.FileKey == "denied" {
				return nil, "", ErrScopeDenied
			}
			return io.NopCloser(bytes.NewReader(minimalTestJPEG('A'))), msg.FileName, nil
		},
	}
	msg := &IncomingMessage{Platform: "octo", MessageType: MessageTypeText, Content: "看图"}
	_, _, _, err := (&Service{}).prepareIMAttachments(context.Background(), msg, adapter)
	if !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("expected ErrScopeDenied fail-closed, got %v", err)
	}
}

func TestPrepareIMQuotedMultiImagePreservesAllAndReportsPartialFailure(t *testing.T) {
	t.Parallel()
	adapter := &concurrentInlineAdapter{
		lifecycleTestAdapter: &lifecycleTestAdapter{},
		downloadFn: func(_ context.Context, msg *IncomingMessage) (io.ReadCloser, string, error) {
			if msg.FileKey == "https://cdn.deepminer.com.cn/f/3.jpg" {
				return nil, "", errors.New("download failed")
			}
			return io.NopCloser(bytes.NewReader(minimalTestJPEG('Q'))), msg.FileName, nil
		},
	}
	msg := &IncomingMessage{
		Platform:    "octo",
		MessageType: MessageTypeText,
		Content:     "对比引用里的图",
		Quote: &QuotedMessage{
			MessageID:   "88",
			Content:     "四张图",
			NonTextType: "image",
			FileKey:     "https://cdn.deepminer.com.cn/f/1.jpg",
			FileName:    "1.jpg",
			Attachments: []QuotedAttachment{
				{NonTextType: "image", FileKey: "https://cdn.deepminer.com.cn/f/1.jpg", FileName: "1.jpg", FileSize: 12},
				{NonTextType: "image", FileKey: "https://cdn.deepminer.com.cn/f/2.jpg", FileName: "2.jpg", FileSize: 12},
				{NonTextType: "image", FileKey: "https://cdn.deepminer.com.cn/f/3.jpg", FileName: "3.jpg", FileSize: 12},
				{NonTextType: "image", FileKey: "https://cdn.deepminer.com.cn/f/4.jpg", FileName: "4.jpg", FileSize: 12},
			},
		},
	}
	attachments, imageURLs, _, err := (&Service{}).prepareIMAttachments(context.Background(), msg, adapter)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(attachments) != 3 || len(imageURLs) != 3 {
		t.Fatalf("got attachments=%d images=%d, want 3", len(attachments), len(imageURLs))
	}
	if !msg.Quote.AttachmentReady || !strings.Contains(msg.Quote.AttachmentError, "3/4") {
		t.Fatalf("expected honest partial quote state, got ready=%v err=%q", msg.Quote.AttachmentReady, msg.Quote.AttachmentError)
	}
	ctxText := formatQuotedContext(msg.Quote)
	if !strings.Contains(ctxText, "已读取部分内容") || !strings.Contains(ctxText, "不要猜测") {
		t.Fatalf("quoted context missing honest partial-failure boundary: %q", ctxText)
	}
}
