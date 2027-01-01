package switchyard

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	schemeHMAC       = "hmac-sha256"
	schemeStripe     = "stripe"
	schemeStandard   = "standard"
	defaultSignature = "X-Hub-Signature-256"
	webhookTolerance = 300
	maxPublicBody    = 256 * 1024
	minWebhookSecret = 16
	maxWebhookSecret = 200
	deliveryMemory   = 72 * time.Hour
	webhookRefused   = "The webhook address or the signature is not correct."
)

var (
	signatureHeader = regexp.MustCompile(`^[A-Za-z0-9-]{1,80}$`)
	passedHeader    = regexp.MustCompile(`^(content-type|user-agent|webhook-id|webhook-timestamp|x-[a-z0-9-]+)$`)
	blockedHeader   = regexp.MustCompile(`^(x-forwarded-.*|x-real-ip|x-nf-.*|x-vercel-.*|x-amz-.*|x-envoy-.*|x-request-start|x-api-key|x-auth-.*)$`)
	hexDigest       = regexp.MustCompile(`(?i)^[0-9a-f]{64}$`)
	base64Digest    = regexp.MustCompile(`^[A-Za-z0-9+/_-]{43}=?$`)
	unixTime        = regexp.MustCompile(`^\d{1,12}$`)
	shaPrefix       = regexp.MustCompile(`(?i)^sha256=`)
)

type webhook struct {
	ID             string  `json:"id"`
	WorkflowID     string  `json:"workflowId"`
	WorkflowName   string  `json:"workflowName"`
	Scheme         string  `json:"scheme"`
	Header         *string `json:"header"`
	Hint           string  `json:"hint"`
	Path           string  `json:"path"`
	LastReceivedAt *string `json:"lastReceivedAt"`
}

const webhookColumns = `SELECT h.id, h.workflow_id, w.name, h.scheme, NULLIF(h.header, ''), h.hint, h.last_received_at
  FROM webhooks h JOIN workflows w ON w.id = h.workflow_id`

func scanWebhook(row scanner) (webhook, error) {
	var h webhook
	err := row.Scan(&h.ID, &h.WorkflowID, &h.WorkflowName, &h.Scheme, &h.Header, &h.Hint, &h.LastReceivedAt)
	h.Path = "/switchyard/api/v1/hooks/" + h.ID
	return h, err
}

func (s *Service) webhooks() ([]webhook, error) {
	return collect(s.db, scanWebhook, webhookColumns+" ORDER BY h.created_at DESC, h.rowid DESC")
}

type webhookRequest struct {
	Scheme string  `json:"scheme"`
	Header string  `json:"header"`
	Secret *string `json:"secret"`
}

func (s *Service) saveWebhook(workflowID string, request webhookRequest) (*webhook, string, error) {
	if request.Scheme != schemeHMAC && request.Scheme != schemeStripe && request.Scheme != schemeStandard {
		return nil, "", bad("The scheme must be one of: hmac-sha256, stripe, standard.")
	}
	header := ""
	if request.Scheme == schemeHMAC {
		header = strings.TrimSpace(request.Header)
		if header == "" {
			header = defaultSignature
		}
		if !signatureHeader.MatchString(header) {
			return nil, "", bad("The header name can have letters, digits and hyphens.")
		}
	}
	current, err := scanWebhook(s.db.QueryRow(webhookColumns+" WHERE h.workflow_id = ?", workflowID))
	creating := notFound(err)
	if err != nil && !creating {
		return nil, "", err
	}
	if creating {
		found, err := exists(s.db, "SELECT 1 FROM workflows WHERE id = ?", workflowID)
		if err != nil {
			return nil, "", err
		}
		if !found {
			return nil, "", missing("Workflow")
		}
	}
	secret, generated := "", ""
	if request.Secret != nil {
		secret = strings.TrimSpace(*request.Secret)
	}
	if secret == "" && (creating || request.Secret != nil) {
		random := make([]byte, 24)
		if _, err := rand.Read(random); err != nil {
			return nil, "", err
		}
		generated = "whsec_" + base64.StdEncoding.EncodeToString(random)
		secret = generated
	}
	if secret != "" && len(secret) < minWebhookSecret {
		return nil, "", bad("A signing secret needs %d characters or more. Keep the field empty to get a new secret.", minWebhookSecret)
	}
	if len(secret) > maxWebhookSecret {
		return nil, "", bad("A signing secret has a maximum of %d characters.", maxWebhookSecret)
	}
	if strings.ContainsAny(secret, "\r\n\x00") {
		return nil, "", bad("A signing secret is one line of text.")
	}
	id := current.ID
	if creating {
		id = core.NewID()
	}
	if secret != "" {
		if err := s.deps.Keys.Set(webhookAccount(id), secret); err != nil {
			return nil, "", err
		}
	}
	err = s.tx(func(tx *sql.Tx) error {
		details := map[string]any{"scheme": request.Scheme, "workflowId": workflowID}
		if creating {
			if _, err := tx.Exec("INSERT INTO webhooks (id, workflow_id, scheme, header, hint, created_at) VALUES (?, ?, ?, ?, ?, ?)",
				id, workflowID, request.Scheme, header, hint(secret), core.ISO(time.Now())); err != nil {
				return err
			}
			return audit(tx, "", "webhook.created", id, details)
		}
		if _, err := tx.Exec("UPDATE webhooks SET scheme = ?, header = ?, hint = CASE WHEN ? = '' THEN hint ELSE ? END WHERE id = ?",
			request.Scheme, header, secret, hint(secret), id); err != nil {
			return err
		}
		return audit(tx, "", "webhook.changed", id, details)
	})
	if err != nil {
		if creating {
			s.forgetSecret(webhookAccount(id))
		}
		return nil, "", err
	}
	saved, err := scanWebhook(s.db.QueryRow(webhookColumns+" WHERE h.id = ?", id))
	return &saved, generated, err
}

func (s *Service) deleteWebhook(workflowID string) error {
	var id string
	err := s.tx(func(tx *sql.Tx) error {
		err := tx.QueryRow("DELETE FROM webhooks WHERE workflow_id = ? RETURNING id", workflowID).Scan(&id)
		if notFound(err) {
			return missing("Webhook")
		}
		if err != nil {
			return err
		}
		return audit(tx, "", "webhook.removed", id, map[string]any{"workflowId": workflowID})
	})
	if err == nil {
		s.forgetSecret(webhookAccount(id))
	}
	return err
}

func decodeDigest(value string) []byte {
	value = strings.TrimSpace(value)
	if hexDigest.MatchString(value) {
		digest, _ := hex.DecodeString(value)
		return digest
	}
	if base64Digest.MatchString(value) {
		plain := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimSuffix(value, "="))
		digest, err := base64.RawStdEncoding.DecodeString(plain)
		if err == nil {
			return digest
		}
	}
	return nil
}

func freshTime(value string, now time.Time) bool {
	if !unixTime.MatchString(value) {
		return false
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	return err == nil && math.Abs(float64(now.UnixMilli())/1000-float64(seconds)) <= webhookTolerance
}

func sign(key []byte, parts ...[]byte) []byte {
	mac := hmac.New(sha256.New, key)
	for _, part := range parts {
		mac.Write(part)
	}
	return mac.Sum(nil)
}

func verifySignature(scheme, header, secret string, body []byte, headers http.Header, now time.Time) (deliveryID, reason string) {
	const wrong = "The signature does not agree with the body."
	switch scheme {
	case schemeHMAC:
		if header == "" {
			header = defaultSignature
		}
		sent := headers.Get(header)
		if sent == "" {
			return "", "The header " + header + " is missing."
		}
		digest := decodeDigest(shaPrefix.ReplaceAllString(strings.TrimSpace(sent), ""))
		if digest == nil {
			return "", "The signature is not a SHA-256 digest in hex or base64."
		}
		if !hmac.Equal(digest, sign([]byte(secret), body)) {
			return "", wrong
		}
		return "", ""
	case schemeStripe:
		sent := headers.Get("Stripe-Signature")
		if sent == "" {
			return "", "The header Stripe-Signature is missing."
		}
		timestamp := ""
		var signatures []string
		for _, part := range strings.Split(sent, ",") {
			key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
			switch {
			case key == "t" && timestamp == "":
				timestamp = value
			case key == "v1":
				signatures = append(signatures, value)
			}
		}
		if !freshTime(timestamp, now) {
			return "", "The timestamp is missing or too old."
		}
		expected := sign([]byte(secret), []byte(timestamp+"."), body)
		for _, signature := range signatures {
			if digest, err := hex.DecodeString(signature); err == nil && hmac.Equal(digest, expected) {
				return "stripe:" + timestamp + ":" + hex.EncodeToString(expected), ""
			}
		}
		return "", wrong
	default:
		id, timestamp, sent := headers.Get("Webhook-Id"), headers.Get("Webhook-Timestamp"), headers.Get("Webhook-Signature")
		if id == "" || sent == "" {
			return "", "The headers webhook-id and webhook-signature are necessary."
		}
		if !freshTime(timestamp, now) {
			return "", "The timestamp is missing or too old."
		}
		key := []byte(secret)
		if encoded, ok := strings.CutPrefix(secret, "whsec_"); ok {
			decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(encoded, "="))
			if err != nil {
				return "", "The signing secret is not base64."
			}
			key = decoded
		}
		expected := sign(key, []byte(id+"."+timestamp+"."), body)
		for _, part := range strings.Fields(sent) {
			version, value, _ := strings.Cut(part, ",")
			if digest, err := base64.StdEncoding.DecodeString(value); version == "v1" && err == nil && hmac.Equal(digest, expected) {
				return "standard:" + id, ""
			}
		}
		return "", wrong
	}
}

func headersForRun(headers http.Header, signature string) map[string]any {
	out := map[string]any{}
	for name, values := range headers {
		key := strings.ToLower(name)
		if key == strings.ToLower(signature) || !passedHeader.MatchString(key) || blockedHeader.MatchString(key) {
			continue
		}
		out[key] = core.Truncate(strings.Join(values, ", "), 1000)
	}
	return out
}

func (s *Service) receiveWebhook(id string, body []byte, headers http.Header, now time.Time) (string, error) {
	refused := fail(401, webhookRefused)
	if !isUUID(id) {
		return "", refused
	}
	hook, err := scanWebhook(s.db.QueryRow(webhookColumns+" WHERE h.id = ?", strings.ToLower(id)))
	if notFound(err) {
		return "", refused
	}
	if err != nil {
		return "", err
	}
	secret, err := s.deps.Keys.Get(webhookAccount(hook.ID))
	if err != nil {
		return "", err
	}
	header := ""
	if hook.Header != nil {
		header = *hook.Header
	}
	if secret == "" {
		s.log("warn", "Switchyard has no signing secret for the webhook of the workflow "+hook.WorkflowID+".")
		return "", refused
	}
	key, reason := verifySignature(hook.Scheme, header, secret, body, headers, now)
	if reason != "" {
		s.log("warn", "Switchyard refused a webhook request for the workflow "+hook.WorkflowID+": "+reason)
		return "", refused
	}
	var parsed any
	if len(bytes.TrimSpace(body)) > 0 && decode(body, &parsed) != nil {
		parsed = nil
	}
	text := ""
	if utf8.Valid(body) && utf8.RuneCount(body) <= maxInputText {
		text = string(body)
	}
	request := newRun{workflowID: hook.WorkflowID, origin: originWebhook, input: map[string]any{
		"text": text, "body": parsed, "headers": headersForRun(headers, header), "webhook": hook.WorkflowName,
	}}
	if request.seed, err = (runRequest{}).seed(); err != nil {
		return "", err
	}
	if key != "" {
		request.delivery = &delivery{webhookID: hook.ID, key: key}
	}
	run, err := s.startRun(request)
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec("UPDATE webhooks SET last_received_at = ? WHERE id = ?", core.ISO(now), hook.ID)
	return run.ID, err
}

type activityEntry struct {
	ID        int64           `json:"id"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Data      json.RawMessage `json:"data"`
	Via       *string         `json:"via"`
	CreatedAt string          `json:"createdAt"`
}

func (s *Service) activity(limit int) ([]activityEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	return collect(s.db, func(row scanner) (activityEntry, error) {
		var entry activityEntry
		var data string
		err := row.Scan(&entry.ID, &entry.Action, &entry.Target, &data, &entry.Via, &entry.CreatedAt)
		entry.Data = json.RawMessage(data)
		return entry, err
	}, "SELECT id, action, target, data, via, created_at FROM audit ORDER BY id DESC LIMIT ?", min(limit, 500))
}
