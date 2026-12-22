package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
)

func (h *IMHandler) originalPickup(c *gin.Context) *im.OriginalPickup {
	c.Header("Cache-Control", "private, no-store, no-transform")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	p, err := h.imService.OpenOriginalPickup(c.Request.Context(), c.Param("id"))
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return nil
	}
	return p
}

// OriginalPickupStatus returns the authenticated recipient's current receipt.
func (h *IMHandler) OriginalPickupStatus(c *gin.Context) {
	if p := h.originalPickup(c); p != nil {
		c.JSON(http.StatusOK, gin.H{"data": p})
	}
}

// ConfirmOriginalPickup records a client digest acknowledgement after transfer.
func (h *IMHandler) ConfirmOriginalPickup(c *gin.Context) {
	p := h.originalPickup(c)
	if p == nil {
		return
	}
	var req struct {
		SHA256 string `json:"sha256"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	if c.ShouldBindJSON(&req) != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	err := p.Confirm(c.Request.Context(), req.SHA256)
	if errors.Is(err, im.ErrPickupPending) {
		c.Header("Retry-After", "1")
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Status(http.StatusNoContent)
}

// DownloadOriginalPickup streams verified bytes, never an object-store URL.
func (h *IMHandler) DownloadOriginalPickup(c *gin.Context) {
	p := h.originalPickup(c)
	if p == nil {
		return
	}
	serveOriginalPickup(c, p.Name, p.SHA256, p.Size, p.Stage, p.Stream)
}

func originalRange(header string, size int64) (int64, int64, bool) {
	if header == "" {
		return 0, size, true
	}
	bounds, ok := strings.CutPrefix(header, "bytes=")
	if !ok || strings.ContainsAny(bounds, "+, \t") {
		return 0, 0, false
	}
	left, right, ok := strings.Cut(bounds, "-")
	if !ok || strings.Contains(right, "-") {
		return 0, 0, false
	}
	if left == "" {
		suffix, err := strconv.ParseInt(right, 10, 64)
		return max(size-max(suffix, 0), 0), size, err == nil && suffix > 0
	}
	start, err := strconv.ParseInt(left, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	if right == "" {
		return start, size, true
	}
	last, err := strconv.ParseInt(right, 10, 64)
	return start, min(last, size-1) + 1, err == nil && last >= start
}

func serveOriginalPickup(c *gin.Context, name, hash string, size int64,
	stage func(context.Context) (*os.File, func(), error),
	stream func(context.Context, io.Writer, *os.File, int64, int64) error,
) {
	ctx := c.Request.Context()
	tag := strconv.Quote(hash)
	header := c.GetHeader("Range")
	if condition := c.GetHeader("If-Range"); header != "" && condition != "" && condition != tag {
		c.AbortWithStatus(http.StatusPreconditionFailed)
		return
	}
	start, end, ok := originalRange(header, size)
	if !ok || len(c.Request.Header.Values("Range")) > 1 {
		c.Header("Content-Range", fmt.Sprintf("bytes */%d", size))
		c.AbortWithStatus(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	f, done, err := stage(ctx)
	if err != nil {
		if errors.Is(err, types.ErrOriginalCapacity) {
			c.AbortWithStatus(http.StatusInsufficientStorage)
			return
		}
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	defer done()
	c.Header("Content-Type", "application/octet-stream")
	c.Header("ETag", tag)
	c.Header("Accept-Ranges", "bytes")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	c.Header("Content-Length", strconv.FormatInt(end-start, 10))
	if header != "" {
		c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, size))
		c.Status(http.StatusPartialContent)
	}
	if err := stream(ctx, c.Writer, f, start, end); err != nil {
		// Never append an error message to the original bytes.
		if !c.Writer.Written() {
			for _, k := range []string{"Content-Length", "Content-Disposition", "Content-Type", "Content-Range", "ETag"} {
				c.Writer.Header().Del(k)
			}
			c.AbortWithStatus(http.StatusNotFound)
		}
		c.Abort()
	}
}
