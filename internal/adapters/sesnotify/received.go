package sesnotify

import (
	"encoding/base64"
	"strings"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// receipt is the part of the notice of a received message that the service
// reads. It has no subject and no header. The decoder does not read
// mail.headers and mail.commonHeaders, because the parser reads the raw message.
type receipt struct {
	Timestamp    string   `json:"timestamp"`
	Recipients   []string `json:"recipients"`
	SpamVerdict  verdict  `json:"spamVerdict"`
	VirusVerdict verdict  `json:"virusVerdict"`
	SPFVerdict   verdict  `json:"spfVerdict"`
	DKIMVerdict  verdict  `json:"dkimVerdict"`
	DMARCVerdict verdict  `json:"dmarcVerdict"`
	Action       struct {
		Type       string `json:"type"`
		Encoding   string `json:"encoding"`
		BucketName string `json:"bucketName"`
		ObjectKey  string `json:"objectKey"`
		KMSKeyARN  string `json:"kmsKeyArn"`
	} `json:"action"`
}

type verdict struct {
	Status string `json:"status"`
}

// Action types of a receipt rule that the service uses.
const (
	actionInline = "SNS"
	actionStored = "S3"
)

// Reasons of the errors of a received message. They go to the logs only.
const (
	reasonContent       = "ses_content"
	reasonRecipients    = "ses_recipients"
	reasonClientSide    = "ses_client_side_encryption"
	reasonNotConfigured = "ses_s3_not_configured"
	reasonLocation      = "ses_s3_location"
)

// verdictOf maps an SES check result to the verdict of the domain. A missing
// value and DISABLED are none.
func verdictOf(v verdict) domain.Verdict {
	switch strings.ToUpper(v.Status) {
	case "PASS":
		return domain.VerdictPass
	case "FAIL":
		return domain.VerdictFail
	case "GRAY":
		return domain.VerdictGray
	case "PROCESSING_FAILED":
		return domain.VerdictUnavailable
	default:
		return domain.VerdictNone
	}
}

// decodeReceived decodes the notice of a received message. An action that the
// service does not use gives no receipt and no error.
func (d Decoder) decodeReceived(m message, id string, receivedAt time.Time) (providernotices.Notification, error) {
	r := m.Receipt
	if r == nil {
		return providernotices.Notification{}, providernotices.Malformed("ses_receipt")
	}
	var content domain.InboundContent
	switch r.Action.Type {
	case actionInline:
		raw, ok := decodeContent(r.Action.Encoding, m.Content)
		if !ok {
			return providernotices.Notification{}, providernotices.Malformed(reasonContent)
		}
		content.Raw = raw
	case actionStored:
		if d.inboundOff {
			// Inbound email is off. The service keeps the behavior of v0.2.0: it
			// does not use the notice, and the route answers 204 (decision D8).
			return providernotices.Notification{}, nil
		}
		if r.Action.KMSKeyARN != "" {
			return providernotices.Notification{}, providernotices.Malformed(reasonClientSide)
		}
		if d.bucket == "" {
			return providernotices.Notification{}, providernotices.Refused(reasonNotConfigured)
		}
		if r.Action.BucketName != d.bucket || r.Action.ObjectKey == "" || !strings.HasPrefix(r.Action.ObjectKey, d.prefix) {
			return providernotices.Notification{}, providernotices.Refused(reasonLocation)
		}
		content.Ref = &domain.ContentRef{Provider: Provider, Location: r.Action.BucketName + "/" + r.Action.ObjectKey}
	default:
		return providernotices.Notification{}, nil
	}
	if m.Mail.MessageID == "" || id == "" {
		return providernotices.Notification{}, providernotices.Malformed("ses_message_id")
	}
	var recipients []domain.Address
	for _, s := range r.Recipients {
		if a := address(s); a != "" {
			recipients = append(recipients, domain.Address(a))
		}
		if len(recipients) >= domain.MaxInboundRecipients {
			break
		}
	}
	if len(recipients) == 0 {
		return providernotices.Notification{}, providernotices.Malformed(reasonRecipients)
	}
	at := receivedAt
	if t, err := time.Parse(time.RFC3339, r.Timestamp); err == nil {
		at = t.UTC()
	}
	return providernotices.Notification{Inbound: []domain.InboundReceipt{{
		NotificationID: id,
		ProviderRef:    domain.ProviderRef{Provider: Provider, ID: m.Mail.MessageID},
		ReceivedAt:     at,
		Recipients:     recipients,
		Verdicts: domain.Verdicts{
			Spam: verdictOf(r.SpamVerdict), Virus: verdictOf(r.VirusVerdict), SPF: verdictOf(r.SPFVerdict),
			DKIM: verdictOf(r.DKIMVerdict), DMARC: verdictOf(r.DMARCVerdict),
		},
		Content: content,
	}}}, nil
}

// decodeContent decodes the content field of a notice with the SNS action.
func decodeContent(encoding, content string) ([]byte, bool) {
	if content == "" {
		return nil, false
	}
	switch strings.ToUpper(encoding) {
	case "BASE64":
		clean := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, content)
		raw, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			return nil, false
		}
		return raw, true
	case "UTF8":
		return []byte(content), true
	}
	return nil, false
}
