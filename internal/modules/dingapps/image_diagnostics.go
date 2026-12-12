package dingapps

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"sync/atomic"
	"time"

	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

// This trace contains only classifications and internal identifiers. Raw errors
// may contain the complete signed URL, including in net/http read errors.
type attachmentTrace struct {
	api                               apiMetadata
	stage, scheme, declared, detected string
	requestID                         string
	status                            int
	operation                         uint64
}

func mediaTypeForLog(header string) string {
	if header == "" {
		return ""
	}
	base, _, _ := mime.ParseMediaType(header)
	switch base {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "image/bmp", "image/tiff", "image/svg+xml", "image/heic", "image/heif", "image/avif", "application/octet-stream", "application/json", "text/html", "text/plain":
		return base
	default:
		return "other"
	}
}

func (d attachmentTrace) warn(log *slog.Logger, b bot, i incoming, p attachmentPart, start time.Time, err error) {
	internal := ""
	var h *httpx.Error
	if errors.As(err, &h) {
		internal = boundedID(h.Code)
	}
	log.Warn("DingTalk attachment import failed", "app_id", b.ID, "inbox_id", i.ID, "part_id", p.ID, "ordinal", p.Ordinal,
		"attachment_kind", p.meta.Kind, "delivery_mode", p.meta.Mode, "error_code", d.stage, "elapsed_ms", time.Since(start).Milliseconds(),
		"source_scheme", d.scheme, "https_upgraded", d.scheme == "http", "download_http_status", d.status, "api_http_status", d.api.Status, "provider_code", d.api.Code,
		"api_request_id", d.api.RequestID, "download_request_id", d.requestID, "network", diagnostic.NetworkClass(err), "declared_mime", d.declared, "detected_mime", d.detected,
		"internal_code", internal, "workspace_operation_id", d.operation)
}

// Downstream storage can wrap a source read failure in a generic write error.
type attachmentBodyReader struct {
	io.Reader
	failure atomic.Pointer[error]
}

func (r *attachmentBodyReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.failure.CompareAndSwap(nil, &err)
	}
	return n, err
}
