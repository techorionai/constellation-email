package httpapi

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/techorionai/constellation-platform-go/clientinfo"

	"github.com/techorionai/constellation-email/internal/app/commands"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// Limits of the provider notification route (contract and decision D9).
const (
	// MaxNotificationBodyBytes is the largest body of a notification.
	MaxNotificationBodyBytes = 512 << 10
	// MaxNotificationHeaders and MaxNotificationHeaderBytes limit the headers that
	// the handler gives to the decoder.
	MaxNotificationHeaders     = 100
	MaxNotificationHeaderBytes = 32 << 10
)

// notificationPattern is the route pattern of the provider notification
// operation. The route has no bearer token.
const notificationPattern = "POST /v1/provider-notifications/{provider}"

type requestKey struct{}

// withRequest is a strict middleware. It puts the HTTP request in the context,
// so that the handler can read the headers (contract decision D5).
func withRequest(f gen.StrictHandlerFunc, _ string) gen.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		return f(context.WithValue(ctx, requestKey{}, r), w, r, req)
	}
}

// source returns the client address of the request, as text. The middleware of
// platform-go sets it with the rule of the trusted proxies (decision D18).
func source(ctx context.Context, r *http.Request) string {
	if info, ok := clientinfo.FromContext(ctx); ok && info.IP.IsValid() {
		return info.IP.String()
	}
	return r.RemoteAddr
}

// notificationPrecheck runs before the generated wrapper reads the body. The
// order is the body size limit, the rate limit, and the media type. The provider
// key and the authenticity come later, in the command.
func (s *Server) notificationPrecheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxNotificationBodyBytes {
			s.refuseSource(r)
			s.writeProblem(w, r, http.StatusRequestEntityTooLarge, CodeContentTooLarge, "Content too large", "The request body is too large.")
			return
		}
		if s.d.NotificationGate != nil {
			if retry, ok := s.d.NotificationGate.Admit(source(r.Context(), r), r.PathValue("provider")); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
				s.writeProblem(w, r, http.StatusTooManyRequests, commands.CodeTooManyRequests, "Too many requests", "Too many requests. Try again later.")
				return
			}
		}
		if typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || typ != "text/plain" {
			s.refuseSource(r)
			s.writeProblem(w, r, http.StatusBadRequest, commands.CodeInvalidNotification, "Invalid request", "The notification is not valid.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxNotificationBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// refuseSource counts a request that the route rejects as a refused request of
// its source (finding R1). Then a client that sends requests that no decoder
// accepts gets 429 and does not use the window of the provider key.
func (s *Server) refuseSource(r *http.Request) {
	if s.d.NotificationGate != nil {
		s.d.NotificationGate.Refuse(source(r.Context(), r))
	}
}

// ProviderNotificationsReceive implements gen.StrictServerInterface. It gives the
// request headers and the body to the command. It has no provider name and no
// provider header name.
func (s *Server) ProviderNotificationsReceive(ctx context.Context, req gen.ProviderNotificationsReceiveRequestObject) (gen.ProviderNotificationsReceiveResponseObject, error) {
	r, ok := ctx.Value(requestKey{}).(*http.Request)
	if !ok || s.d.RecordProviderNotification == nil {
		return nil, errors.New("the provider notification route is not configured")
	}
	headers, ok := copyHeaders(r.Header)
	if !ok {
		if s.d.NotificationGate != nil {
			s.d.NotificationGate.Refuse(source(ctx, r))
		}
		return nil, apperrors.NewBadRequest(commands.CodeInvalidNotification, "The notification is not valid.")
	}
	var body []byte
	if req.Body != nil {
		body = []byte(*req.Body)
	}
	err := s.d.RecordProviderNotification.Execute(ctx, commands.RecordProviderNotification{
		ProviderKey: req.Provider,
		Raw:         providernotices.Raw{Headers: headers, Body: body, ReceivedAt: time.Now().UTC()},
		Source:      source(ctx, r),
	})
	if err != nil {
		return nil, err
	}
	return gen.ProviderNotificationsReceive204Response{
		Headers: gen.ProviderNotificationsReceive204ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// copyHeaders copies the request headers. It returns false if the request has
// more than MaxNotificationHeaders headers or more than MaxNotificationHeaderBytes
// bytes of header data.
func copyHeaders(h http.Header) (map[string][]string, bool) {
	if len(h) > MaxNotificationHeaders {
		return nil, false
	}
	out := make(map[string][]string, len(h))
	size := 0
	for k, vs := range h {
		size += len(k)
		cp := make([]string, len(vs))
		for i, v := range vs {
			size += len(v)
			cp[i] = v
		}
		if size > MaxNotificationHeaderBytes {
			return nil, false
		}
		out[k] = cp
	}
	return out, true
}
