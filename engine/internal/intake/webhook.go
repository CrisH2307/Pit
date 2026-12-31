package intake

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/CrisH2307/Pit/engine/internal/store"
)

// maxPayload is the largest webhook that GitHub sends.
const maxPayload = 25 << 20

// Webhook receives events from GitHub. It is optional and only makes Pit react faster than polling.
type Webhook struct {
	Store  *store.Store
	Repo   string
	Secret string
	Log    *slog.Logger
}

func (h *Webhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPayload))
	if err != nil {
		http.Error(w, "cannot read the body", http.StatusBadRequest)
		return
	}
	if !signed(body, r.Header.Get("X-Hub-Signature-256"), h.Secret) {
		http.Error(w, "wrong signature", http.StatusUnauthorized)
		return
	}
	delivery, event := r.Header.Get("X-GitHub-Delivery"), r.Header.Get("X-GitHub-Event")
	var payload struct {
		Repository struct {
			FullName string `json:"full_name"`
		}
		Issue       struct{ Number int }
		PullRequest struct{ Number int } `json:"pull_request"`
	}
	if delivery == "" || event == "" || json.Unmarshal(body, &payload) != nil {
		http.Error(w, "not a GitHub event", http.StatusBadRequest)
		return
	}
	if !strings.EqualFold(payload.Repository.FullName, h.Repo) {
		w.WriteHeader(http.StatusAccepted) // The App can be installed on more repositories than Pit watches.
		return
	}
	// The payload is only a hint. The job reads the current content from GitHub.
	number := max(payload.Issue.Number, payload.PullRequest.Number)
	repo, err := h.Store.Repo(r.Context(), h.Repo)
	if err == nil {
		err = h.Store.SaveDelivery(r.Context(), repo.ID, delivery, event, number)
	}
	if err != nil {
		h.Log.Error("cannot save a webhook", "delivery", delivery, "error", err)
		http.Error(w, "cannot save the event", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// signed checks the HMAC that GitHub adds to each webhook.
func signed(body []byte, header, secret string) bool {
	sent, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil || secret == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(sent, mac.Sum(nil))
}
