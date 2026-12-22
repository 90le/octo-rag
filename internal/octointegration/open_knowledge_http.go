package octointegration

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// OpenKnowledge is registered exclusively on the enforced workspace admin group.
func (h *Handler) OpenKnowledge(c *gin.Context) {
	var in *OpenKnowledgeConfig
	if c.Request.Method != http.MethodGet {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		dec := json.NewDecoder(c.Request.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || in == nil || dec.Decode(new(any)) != io.EOF || in.KnowledgeBaseIDs == nil || in.Channels == nil {
			respond(c, 0, nil, ErrInvalid)
			return
		}
	}
	out, err := h.store.OpenConfiguration(c.Request.Context(), tenant(c), in, c.Request.Method == http.MethodPut, h.openFiles)
	c.Header("Cache-Control", "private, no-store")
	respond(c, http.StatusOK, out, err)
}
