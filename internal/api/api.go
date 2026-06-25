// Package api exposes the fixed HTTP contract over the durable store.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/vashkar-vicky/coinkeep/internal/store"
)

type Server struct {
	st          *store.Store
	corsOrigins []string
}

func NewServer(st *store.Store, corsOrigins []string) *Server {
	return &Server{st: st, corsOrigins: corsOrigins}
}

// Routes wires the mandated contract on a chi router. CORS lets a separately
// deployed browser frontend call the API (origins from ECONOMY_CORS_ORIGINS;
// the custom Idempotency-Key request header is allowed and Idempotent-Replay is
// exposed so the UI can show replays). Recoverer turns any panic on a
// pathological request into a 500 instead of crashing the process.
func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   s.corsOrigins,
		AllowedMethods:   []string{http.MethodGet, http.MethodPost, http.MethodOptions},
		AllowedHeaders:   []string{"Content-Type", "Idempotency-Key"},
		ExposedHeaders:   []string{"Idempotent-Replay"},
		AllowCredentials: false,
		MaxAge:           300,
	}))
	r.Use(middleware.Recoverer)

	r.Post("/v1/wallets/{playerId}/credit", s.handleCredit)
	r.Post("/v1/wallets/{playerId}/purchase", s.handlePurchase)
	r.Post("/v1/rewards/{rewardId}/claim", s.handleClaim)
	r.Get("/v1/wallets/{playerId}", s.handleGetWallet)
	r.Get("/healthz", s.handleHealth)
	return r
}

func (s *Server) handleCredit(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	playerID := chi.URLParam(r, "playerId")
	if err := validateID("playerId", playerID, maxPlayerLen); err != nil {
		writeBadRequest(w, err)
		return
	}
	idemKey := r.Header.Get("Idempotency-Key")
	if err := validateKey(idemKey); err != nil {
		writeBadRequest(w, err)
		return
	}
	raw, err := readBody(w, r)
	if err != nil {
		writeBadRequest(w, err)
		return
	}
	var req struct {
		Amount int64  `json:"amount"`
		Reason string `json:"reason"`
	}
	if err := decodeStrict(raw, &req); err != nil {
		writeBadRequest(w, err)
		return
	}
	if err := validateAmount("amount", req.Amount); err != nil {
		writeBadRequest(w, err)
		return
	}
	if err := validateReason(req.Reason); err != nil {
		writeBadRequest(w, err)
		return
	}

	status, body, replay, err := s.st.Credit(ctx, playerID, req.Amount, req.Reason, idemKey, fingerprint(r, raw))
	s.respond(w, status, body, replay, err)
}

func (s *Server) handlePurchase(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	playerID := chi.URLParam(r, "playerId")
	if err := validateID("playerId", playerID, maxPlayerLen); err != nil {
		writeBadRequest(w, err)
		return
	}
	idemKey := r.Header.Get("Idempotency-Key")
	if err := validateKey(idemKey); err != nil {
		writeBadRequest(w, err)
		return
	}
	raw, err := readBody(w, r)
	if err != nil {
		writeBadRequest(w, err)
		return
	}
	var req struct {
		ItemID string `json:"itemId"`
		Price  int64  `json:"price"`
	}
	if err := decodeStrict(raw, &req); err != nil {
		writeBadRequest(w, err)
		return
	}
	if err := validateID("itemId", req.ItemID, maxIDLen); err != nil {
		writeBadRequest(w, err)
		return
	}
	if err := validateAmount("price", req.Price); err != nil {
		writeBadRequest(w, err)
		return
	}

	status, body, replay, err := s.st.Purchase(ctx, playerID, req.ItemID, req.Price, idemKey, fingerprint(r, raw))
	s.respond(w, status, body, replay, err)
}

func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	rewardID := chi.URLParam(r, "rewardId")
	if err := validateID("rewardId", rewardID, maxIDLen); err != nil {
		writeBadRequest(w, err)
		return
	}
	raw, err := readBody(w, r)
	if err != nil {
		writeBadRequest(w, err)
		return
	}
	var req struct {
		PlayerID string `json:"playerId"`
	}
	if err := decodeStrict(raw, &req); err != nil {
		writeBadRequest(w, err)
		return
	}
	if err := validateID("playerId", req.PlayerID, maxPlayerLen); err != nil {
		writeBadRequest(w, err)
		return
	}

	// Claim dedups structurally on (rewardId, playerId); the Idempotency-Key
	// header is optional and only recorded for provenance.
	status, body, replay, err := s.st.Claim(ctx, rewardID, req.PlayerID, r.Header.Get("Idempotency-Key"))
	s.respond(w, status, body, replay, err)
}

func (s *Server) handleGetWallet(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	playerID := chi.URLParam(r, "playerId")
	if err := validateID("playerId", playerID, maxPlayerLen); err != nil {
		writeBadRequest(w, err)
		return
	}
	view, err := s.st.GetWallet(ctx, playerID)
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.st.Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "down"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// respond writes the result of a store mutation: a typed BizError becomes its
// status+code, an unexpected error becomes 500, otherwise the stored body is
// written verbatim (so replays are byte-identical to the first response).
func (s *Server) respond(w http.ResponseWriter, status int, body []byte, replay bool, err error) {
	if err != nil {
		var be *store.BizError
		if errors.As(err, &be) {
			writeError(w, be.HTTPStatus, be.Code, be.Message, be.Fields)
			return
		}
		writeInternal(w, err)
		return
	}
	if replay {
		w.Header().Set("Idempotent-Replay", "true")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, errf("request body too large or unreadable")
	}
	return raw, nil
}

// fingerprint binds an idempotency key to the exact request that created it, so a
// key reused with a different payload is detected rather than silently replayed.
func fingerprint(r *http.Request, raw []byte) string {
	h := sha256.New()
	h.Write([]byte(r.Method))
	h.Write([]byte{0})
	h.Write([]byte(r.URL.Path))
	h.Write([]byte{0})
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string, fields map[string]any) {
	out := map[string]any{"error": code, "message": msg}
	maps.Copy(out, fields)
	writeJSON(w, status, out)
}

func writeBadRequest(w http.ResponseWriter, err error) {
	writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), nil)
}

func writeInternal(w http.ResponseWriter, err error) {
	log.Printf("internal error: %v", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "an unexpected error occurred", nil)
}
