package mcpserver

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/gerswin/whatsapp-mcp/internal/uploads"
)

// receiveUpload stores the file posted to an address from prepare_upload.
//
// There is no token on this route: the assistant that asked for the address
// often has none to give (it reached the server through OAuth), so the
// unguessable id in the path is the credential. It only allows writing one
// file into a slot that an authenticated session reserved, and the file can
// only be used from that account's sessions.
func (e *endpoint) receiveUpload(c *gin.Context) {
	// A little room over the file limit for the multipart framing.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, uploads.MaxBytes+(1<<20))

	parts, err := c.Request.MultipartReader()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "send the file as multipart form field \"file\", e.g. curl -F file=@/path/to/file <upload_url>"})
		return
	}
	for {
		part, err := parts.NextPart()
		if err != nil {
			status, msg := http.StatusBadRequest, "the request has no form field named \"file\""
			if !errors.Is(err, io.EOF) {
				msg = "could not read the upload"
			}
			c.JSON(status, gin.H{"error": msg})
			return
		}
		if part.FormName() != "file" {
			continue
		}

		// Streamed straight to disk: the file is never held in memory here.
		info, err := e.Uploads.Receive(c.Param("id"), part, part.FileName(), part.Header.Get("Content-Type"))
		if err != nil {
			status := http.StatusBadRequest
			var tooLarge *http.MaxBytesError
			switch {
			case errors.Is(err, uploads.ErrNotFound):
				status = http.StatusNotFound
			case errors.Is(err, uploads.ErrFilled):
				status = http.StatusConflict
			case errors.Is(err, uploads.ErrTooLarge), errors.As(err, &tooLarge):
				status, err = http.StatusRequestEntityTooLarge, uploads.ErrTooLarge
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"upload_id":  info.ID,
			"filename":   info.Filename,
			"size":       info.Size,
			"expires_at": info.Expires.Format(time.RFC3339),
			"next":       "call send_media with this upload_id",
		})
		return
	}
}
