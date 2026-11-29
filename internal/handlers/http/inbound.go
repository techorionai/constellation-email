package httpapi

import (
	"bytes"
	"context"
	"strings"

	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/handlers/apimap"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
)

// InboundMessagesList implements gen.StrictServerInterface.
func (s *Server) InboundMessagesList(ctx context.Context, req gen.InboundMessagesListRequestObject) (gen.InboundMessagesListResponseObject, error) {
	q := queries.ListInboundMessages{ReceivedFrom: req.Params.ReceivedFrom, ReceivedTo: req.Params.ReceivedTo}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	res, err := s.d.ListInboundMessages.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.InboundMessageSummary, 0, len(res.Items))
	for _, it := range res.Items {
		item, err := apimap.InboundSummary(it)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.InboundMessagePage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.InboundMessagesList200JSONResponse{
		Body:    page,
		Headers: gen.InboundMessagesList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// InboundMessagesGet implements gen.StrictServerInterface.
func (s *Server) InboundMessagesGet(ctx context.Context, req gen.InboundMessagesGetRequestObject) (gen.InboundMessagesGetResponseObject, error) {
	m, err := s.d.GetInboundMessage.Execute(ctx, queries.GetInboundMessage{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.InboundMessage(m)
	if err != nil {
		return nil, err
	}
	return gen.InboundMessagesGet200JSONResponse{
		Body:    body,
		Headers: gen.InboundMessagesGet200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// InboundMessagesGetRaw implements gen.StrictServerInterface. The raw bytes come
// from an unknown sender. The response is a download with the type
// message/rfc822.
func (s *Server) InboundMessagesGetRaw(ctx context.Context, req gen.InboundMessagesGetRawRequestObject) (gen.InboundMessagesGetRawResponseObject, error) {
	id := req.Id.String()
	res, err := s.d.GetInboundRaw.Execute(ctx, queries.GetInboundRaw{ID: id})
	if err != nil {
		return nil, err
	}
	raw := res.Data
	return gen.InboundMessagesGetRaw200Messagerfc822Response{
		Body:          &slotBody{Reader: bytes.NewReader(raw), release: res.Release},
		ContentLength: int64(len(raw)),
		Headers: gen.InboundMessagesGetRaw200ResponseHeaders{
			CacheControl: cacheControl, Pragma: pragma, XContentTypeOptions: "nosniff",
			ContentDisposition: `attachment; filename="` + id + `.eml"`,
		},
	}, nil
}

// InboundMessagesGetAttachment implements gen.StrictServerInterface. The content
// type is application/octet-stream. The declared type of the sender is not used.
func (s *Server) InboundMessagesGetAttachment(ctx context.Context, req gen.InboundMessagesGetAttachmentRequestObject) (gen.InboundMessagesGetAttachmentResponseObject, error) {
	res, err := s.d.GetInboundAttachment.Execute(ctx, queries.GetInboundAttachment{ID: req.Id.String(), Index: int(req.Index)})
	if err != nil {
		return nil, err
	}
	return gen.InboundMessagesGetAttachment200ApplicationoctetStreamResponse{
		Body:          &slotBody{Reader: bytes.NewReader(res.Data), release: res.Release},
		ContentLength: int64(len(res.Data)),
		Headers: gen.InboundMessagesGetAttachment200ResponseHeaders{
			CacheControl: cacheControl, Pragma: pragma, XContentTypeOptions: "nosniff",
			ContentDisposition: "attachment; filename*=UTF-8''" + percentEncode(res.Filename),
		},
	}, nil
}

// slotBody is a response body that frees its semaphore slot when the writer closes
// it. The generated visit code closes the body after it writes the response, also
// when the write fails or the write timeout ends it. So a slow client holds the
// slot, and the number of raw messages in memory has a limit (R19).
type slotBody struct {
	*bytes.Reader
	release func()
}

// Close frees the slot. More than one call is safe.
func (b *slotBody) Close() error {
	if b.release != nil {
		b.release()
	}
	return nil
}

// percentEncode encodes a value as RFC 8187 requires. It keeps the characters
// attr-char and encodes each other byte of the UTF-8 form as %XX.
func percentEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.IndexByte("!#$&+-.^_`|~", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0F])
		}
	}
	return b.String()
}
