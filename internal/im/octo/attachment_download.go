package octo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/utils"
)

const (
	attachmentCDN             = "cdn.deepminer.com.cn"
	attachmentPinEnv          = "OCTO_RAG_IM_CDN_IP"
	maxAttachmentBytes        = 20 << 20
	attachmentMaxIdlePerHost  = 16
	attachmentIdleConnTimeout = 60 * time.Second
)

func newAttachmentTransport(pin string) (*http.Transport, error) {
	cfg := utils.DefaultSSRFSafeHTTPClientConfig()
	cfg.DisableKeepAlives = false
	tr := utils.NewSSRFSafeTransport(cfg)
	tr.MaxIdleConnsPerHost = attachmentMaxIdlePerHost
	tr.IdleConnTimeout = attachmentIdleConnTimeout
	if pin != "" {
		ip := net.ParseIP(pin)
		if !utils.IsPublicIP(ip) {
			return nil, errors.New("invalid Octo attachment CDN public address")
		}
		tr.DialContext = pinnedAttachmentDial(ip, tr.DialContext)
	}
	return tr, nil
}

// attachmentClient never inherits API credentials, cookies or redirects.
// A process-level address can replace synthetic DNS only for this exact
// origin. Keep the hostname in the URL for Host, SNI and certificate checks.
func attachmentClient(raw, pin string) (*http.Client, error) {
	if err := validateAttachmentURLAndPolicy(raw, pin); err != nil {
		return nil, err
	}
	tr, err := newAttachmentTransport(pin)
	if err != nil {
		return nil, err
	}
	cfg := utils.DefaultSSRFSafeHTTPClientConfig()
	return &http.Client{
		Timeout:       cfg.Timeout,
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

func validateAttachmentURLAndPolicy(raw, pin string) error {
	if len(raw) > 2048 || !validFileURL(raw, false) {
		return errors.New("untrusted Octo attachment URL")
	}
	if err := utils.CheckSSRFWhitelistOnly(attachmentCDN); err != nil {
		return errors.New("octo attachment CDN blocked by outbound policy")
	}
	if pin == "" {
		if err := utils.ValidateURLForSSRF(raw); err != nil {
			return errors.New("octo attachment CDN resolution or outbound policy rejected")
		}
	} else {
		ip := net.ParseIP(pin)
		if !utils.IsPublicIP(ip) {
			return errors.New("invalid Octo attachment CDN public address")
		}
	}
	return nil
}

func (a *Adapter) pooledAttachmentClient(raw, pin string) (*http.Client, error) {
	if err := validateAttachmentURLAndPolicy(raw, pin); err != nil {
		return nil, err
	}
	if a == nil {
		return attachmentClient(raw, pin)
	}
	a.attachmentPoolMu.Lock()
	if a.attachmentPool == nil {
		a.attachmentPool = make(map[string]*http.Transport)
	}
	tr := a.attachmentPool[pin]
	if tr == nil {
		var err error
		tr, err = newAttachmentTransport(pin)
		if err != nil {
			a.attachmentPoolMu.Unlock()
			return nil, err
		}
		a.attachmentPool[pin] = tr
	}
	a.attachmentPoolMu.Unlock()
	cfg := utils.DefaultSSRFSafeHTTPClientConfig()
	return &http.Client{
		Timeout:       cfg.Timeout,
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

type attachmentDial func(context.Context, string, string) (net.Conn, error)

func pinnedAttachmentDial(ip net.IP, dial attachmentDial) attachmentDial {
	target := net.JoinHostPort(ip.String(), "443")
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !strings.EqualFold(addr, attachmentCDN+":443") {
			return nil, errors.New("unexpected Octo attachment destination")
		}
		return dial(ctx, network, target)
	}
}

// DownloadFile reads one authorized Octo attachment without exposing its URL in errors.
func (a *Adapter) DownloadFile(ctx context.Context, msg *im.IncomingMessage) (io.ReadCloser, string, error) {
	if msg == nil {
		return nil, "", errors.New("missing Octo file")
	}
	if msg.FileSize > maxAttachmentBytes {
		return nil, "", errors.New("octo attachment exceeds limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	client, err := a.pooledAttachmentClient(msg.FileKey, strings.TrimSpace(os.Getenv(attachmentPinEnv)))
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, msg.FileKey, nil)
	if err != nil {
		return nil, "", errors.New("invalid Octo attachment request")
	}
	resp, err := downloadAttachmentRequest(ctx, client, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if im.IsPlatformWriteBlocked(err) {
			return nil, "", err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "", errors.New("octo attachment download timed out")
		}
		return nil, "", errors.New("octo attachment connection unavailable")
	}
	return readAttachment(resp, msg.FileName)
}

func downloadAttachmentRequest(
	ctx context.Context, client *http.Client, req *http.Request,
) (*http.Response, error) {
	if err := im.CheckPlatformWrite(ctx); err != nil {
		return nil, err
	}
	return client.Do(req)
}

func readAttachment(resp *http.Response, name string) (io.ReadCloser, string, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("octo attachment rejected (HTTP %d)", resp.StatusCode)
	}
	if resp.ContentLength > maxAttachmentBytes {
		return nil, "", errors.New("octo attachment exceeds limit")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil || len(data) > maxAttachmentBytes {
		return nil, "", errors.New("octo attachment exceeds limit or download failed")
	}
	return io.NopCloser(bytes.NewReader(data)), name, nil
}
