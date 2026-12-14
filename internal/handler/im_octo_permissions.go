package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/gin-gonic/gin"
)

// Accept exactly one object. Duplicate audience keys or a second JSON
// document must not silently change the user or switch a group to a DM.
func decodeOctoPreview(body io.Reader) (string, string, bool, error) {
	d := json.NewDecoder(body)
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return "", "", false, im.ErrOctoPrivateInvalid
	}
	var uid, scope string
	var private bool
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return "", "", false, im.ErrOctoPrivateInvalid
		}
		seen[key] = true
		value, err := d.Token()
		if err != nil {
			return "", "", false, err
		}
		switch key {
		case "uid":
			uid, ok = value.(string)
		case "scope_id":
			scope, ok = value.(string)
		case "private":
			private, ok = value.(bool)
		default:
			ok = false
		}
		if !ok {
			return "", "", false, im.ErrOctoPrivateInvalid
		}
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') || uid == "" || len(uid) > 128 || len(scope) > 128 || private == seen["scope_id"] || !private && scope == "" {
		return "", "", false, im.ErrOctoPrivateInvalid
	}
	if _, err = d.Token(); err != io.EOF {
		return "", "", false, im.ErrOctoPrivateInvalid
	}
	return scope, uid, private, nil
}

// PreviewOctoPermissions evaluates an existing channel without initiating a task.
func (h *IMHandler) PreviewOctoPermissions(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	scope, uid, private, err := decodeOctoPreview(c.Request.Body)
	if err != nil {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	out, err := h.imService.PreviewOctoPermissions(c.Request.Context(), c.Param("id"), scope, uid, private)
	if errors.Is(err, im.ErrWebOwnerForbidden) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if err != nil {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}
