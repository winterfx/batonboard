package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// Attachments are staged in a per-owner queue (task_attachments /
// conversation_attachments) until a dispatch drains the pending rows into the
// WS frame; the daemon writes them into the workspace. Queue semantics —
// rather than binding files to one message — mean an upload that raced a
// failed dispatch is simply delivered by the next successful one.
const (
	maxAttachmentSize    = 5 << 20 // per file
	maxPendingPerOwner   = 8
	maxFilesPerUpload    = 4
	multipartMemoryLimit = 8 << 20
)

// attachmentQueue names one staging table and its owner column. Values are
// compile-time constants (never user input) so they can be spliced into SQL.
type attachmentQueue struct {
	table    string
	ownerCol string
}

var (
	taskAttachmentQueue = attachmentQueue{table: "task_attachments", ownerCol: "task_id"}
	convAttachmentQueue = attachmentQueue{table: "conversation_attachments", ownerCol: "conversation_id"}
)

type attachmentMeta struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// handleUploadTaskAttachments accepts multipart file uploads for a task and
// stages them for the next dispatch. Only the task's reviewer may upload;
// archived tasks reject.
func (s *Server) handleUploadTaskAttachments(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task", "message": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if !requireReviewer(w, task, u) {
		return
	}
	if task.ArchivedAt != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "archived"})
		return
	}
	s.stageAttachmentUpload(w, r, taskAttachmentQueue, taskID)
}

// handleUploadConversationAttachments stages multipart file uploads for a
// chat-mode conversation; they ride the next message's turn dispatch into the
// conversation workspace. Only the conversation's owner may upload.
func (s *Server) handleUploadConversationAttachments(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	var one int
	err := s.db.QueryRowContext(r.Context(),
		`SELECT 1 FROM conversations WHERE id = ? AND user_id = ?`, convID, u.ID).Scan(&one)
	if err == sql.ErrNoRows {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_conversation", "message": err.Error()})
		return
	}
	s.stageAttachmentUpload(w, r, convAttachmentQueue, convID)
}

// stageAttachmentUpload is the shared multipart → staging-queue path: parses
// the form, enforces the per-upload and per-owner limits, and inserts the
// blobs. Callers have already authorized the owner.
func (s *Server) stageAttachmentUpload(w http.ResponseWriter, r *http.Request, q attachmentQueue, ownerID string) {
	if err := r.ParseMultipartForm(multipartMemoryLimit); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_multipart", "message": err.Error()})
		return
	}
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no_files"})
		return
	}
	if len(files) > maxFilesPerUpload {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "too_many_files", "message": fmt.Sprintf("max %d files per upload", maxFilesPerUpload),
		})
		return
	}

	var pending int
	if err := s.db.QueryRowContext(r.Context(), `
		SELECT COUNT(*) FROM `+q.table+`
		WHERE `+q.ownerCol+`=? AND delivered_at IS NULL`, ownerID).Scan(&pending); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "count_pending", "message": err.Error()})
		return
	}
	if pending+len(files) > maxPendingPerOwner {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "too_many_pending", "message": fmt.Sprintf("max %d undelivered attachments", maxPendingPerOwner),
		})
		return
	}

	out := make([]attachmentMeta, 0, len(files))
	for _, fh := range files {
		if fh.Size > maxAttachmentSize {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
				"error": "file_too_large", "message": fmt.Sprintf("%s exceeds %dMB", fh.Filename, maxAttachmentSize>>20),
			})
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "open_file", "message": err.Error()})
			return
		}
		data, err := io.ReadAll(io.LimitReader(f, maxAttachmentSize+1))
		_ = f.Close()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read_file", "message": err.Error()})
			return
		}
		if len(data) > maxAttachmentSize {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
				"error": "file_too_large", "message": fmt.Sprintf("%s exceeds %dMB", fh.Filename, maxAttachmentSize>>20),
			})
			return
		}
		name := strings.TrimSpace(fh.Filename)
		if name == "" {
			name = "file"
		}
		sum := sha256.Sum256(data)
		id := uuid.NewString()
		if _, err := s.db.ExecContext(r.Context(), `
			INSERT INTO `+q.table+` (id, `+q.ownerCol+`, name, size, sha256, content)
			VALUES (?, ?, ?, ?, ?, ?)`,
			id, ownerID, name, int64(len(data)), hex.EncodeToString(sum[:]), data); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "store_attachment", "message": err.Error()})
			return
		}
		out = append(out, attachmentMeta{ID: id, Name: name, Size: int64(len(data))})
	}
	writeJSON(w, http.StatusOK, map[string]any{"attachments": out})
}

// pendingAttachments loads the owner's undelivered attachment queue, oldest
// first, ready to ride a dispatch frame.
func pendingAttachments(ctx context.Context, dbc *sql.DB, q attachmentQueue, ownerID string) ([]protocol.Attachment, []string, error) {
	rows, err := dbc.QueryContext(ctx, `
		SELECT id, name, sha256, content FROM `+q.table+`
		WHERE `+q.ownerCol+`=? AND delivered_at IS NULL
		ORDER BY created_at`, ownerID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	var atts []protocol.Attachment
	var ids []string
	for rows.Next() {
		var id, name, sum string
		var content []byte
		if err := rows.Scan(&id, &name, &sum, &content); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		atts = append(atts, protocol.Attachment{Name: name, Data: content, SHA256: sum})
	}
	return atts, ids, rows.Err()
}

// markAttachmentsDelivered stamps queue entries after a successful dispatch
// send. Best-effort: a missed stamp only means a harmless re-delivery (same
// name + content overwrite in the workspace).
func markAttachmentsDelivered(ctx context.Context, dbc *sql.DB, q attachmentQueue, ids []string) {
	if len(ids) == 0 {
		return
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, db.NowISO())
	ph := make([]string, len(ids))
	for i, id := range ids {
		ph[i] = "?"
		args = append(args, id)
	}
	_, _ = dbc.ExecContext(ctx, `
		UPDATE `+q.table+` SET delivered_at=?
		WHERE id IN (`+strings.Join(ph, ",")+`)`, args...)
}

// pendingAttachmentMetas returns just the name/size of the undelivered queue —
// used to stamp the user message row without pulling blob content.
func pendingAttachmentMetas(ctx context.Context, dbc *sql.DB, q attachmentQueue, ownerID string) []attachmentMeta {
	rows, err := dbc.QueryContext(ctx, `
		SELECT id, name, size FROM `+q.table+`
		WHERE `+q.ownerCol+`=? AND delivered_at IS NULL
		ORDER BY created_at`, ownerID)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []attachmentMeta
	for rows.Next() {
		var m attachmentMeta
		if err := rows.Scan(&m.ID, &m.Name, &m.Size); err != nil {
			return out
		}
		out = append(out, m)
	}
	return out
}
