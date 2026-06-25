//go:build integration

// Package integration exercises the live HTTP contract against a running stack
// (docker compose up). It focuses on the two properties that matter most:
// exactly-once under duplicate requests, and correctness under concurrency on a
// single wallet. Run with:  BASE_URL=http://localhost:8088 go test -tags=integration ./test/...
package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	baseURL = envOr("BASE_URL", "http://localhost:8088")
	client  = &http.Client{Timeout: 15 * time.Second}
	counter int64
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func uniq(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), atomic.AddInt64(&counter, 1))
}

func post(t *testing.T, path, body, idemKey string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

type wallet struct {
	Balance        int64    `json:"balance"`
	Inventory      []string `json:"inventory"`
	ClaimedRewards []string `json:"claimedRewards"`
}

func getWallet(t *testing.T, player string) wallet {
	t.Helper()
	resp, err := client.Get(baseURL + "/v1/wallets/" + player)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	defer resp.Body.Close()
	var w wallet
	if err := json.NewDecoder(resp.Body).Decode(&w); err != nil {
		t.Fatalf("decode wallet: %v", err)
	}
	return w
}

func count(t *testing.T, item string, items []string) int {
	n := 0
	for _, i := range items {
		if i == item {
			n++
		}
	}
	return n
}

// Many concurrent credits sharing ONE idempotency key must apply exactly once.
func TestDuplicateCreditSameKey(t *testing.T) {
	player := uniq("dup")
	key := uniq("k")
	const n = 64
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body := post(t, "/v1/wallets/"+player+"/credit", `{"amount":100,"reason":"battle"}`, key)
			if status != 200 {
				t.Errorf("credit status=%d body=%v", status, body)
			}
			if body["balance"] != float64(100) {
				t.Errorf("every response must show the first balance 100, got %v", body["balance"])
			}
		}()
	}
	wg.Wait()
	if w := getWallet(t, player); w.Balance != 100 {
		t.Fatalf("balance after %d duplicate credits = %d, want 100 (exactly once)", n, w.Balance)
	}
}

// Many concurrent purchases with DISTINCT keys, racing a balance that affords
// exactly one, must yield exactly one success and never a negative balance.
func TestConcurrentPurchaseRace(t *testing.T) {
	player := uniq("race")
	post(t, "/v1/wallets/"+player+"/credit", `{"amount":100,"reason":"seed"}`, uniq("seed"))

	const n = 40
	var success, insufficient int64
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := post(t, "/v1/wallets/"+player+"/purchase", `{"itemId":"gem","price":100}`, uniq("buy"))
			switch status {
			case 200:
				atomic.AddInt64(&success, 1)
			case 409:
				atomic.AddInt64(&insufficient, 1)
			default:
				t.Errorf("unexpected status %d", status)
			}
		}()
	}
	wg.Wait()

	if success != 1 {
		t.Fatalf("exactly one purchase must succeed, got %d successes / %d rejections", success, insufficient)
	}
	w := getWallet(t, player)
	if w.Balance != 0 {
		t.Fatalf("balance = %d, want 0 (no double-spend, no negative)", w.Balance)
	}
	if c := count(t, "gem", w.Inventory); c != 1 {
		t.Fatalf("inventory has %d gems, want exactly 1", c)
	}
}

// Many concurrent purchases with the SAME key must produce one debit, one grant.
func TestDuplicatePurchaseSameKey(t *testing.T) {
	player := uniq("dpur")
	post(t, "/v1/wallets/"+player+"/credit", `{"amount":100,"reason":"seed"}`, uniq("seed"))

	key := uniq("buy")
	const n = 32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := post(t, "/v1/wallets/"+player+"/purchase", `{"itemId":"shield","price":40}`, key)
			if status != 200 {
				t.Errorf("status=%d, want 200 (success or replay)", status)
			}
		}()
	}
	wg.Wait()

	w := getWallet(t, player)
	if w.Balance != 60 {
		t.Fatalf("balance = %d, want 60 (exactly one debit of 40)", w.Balance)
	}
	if c := count(t, "shield", w.Inventory); c != 1 {
		t.Fatalf("inventory has %d shields, want exactly 1", c)
	}
}

// Concurrent claims of the same reward by the same player must grant once.
func TestConcurrentClaimOnce(t *testing.T) {
	player := uniq("clm")
	reward := uniq("reward")
	const n = 24
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := post(t, "/v1/rewards/"+reward+"/claim", `{"playerId":"`+player+`"}`, "")
			if status != 200 {
				t.Errorf("claim status=%d, want 200", status)
			}
		}()
	}
	wg.Wait()

	w := getWallet(t, player)
	if c := count(t, reward, w.ClaimedRewards); c != 1 {
		t.Fatalf("claimedRewards has %d entries for reward, want exactly 1", c)
	}
	if w.Balance != 100 {
		t.Fatalf("balance = %d, want 100 (reward bonus granted exactly once)", w.Balance)
	}
}

// Malformed / unsafe inputs must be rejected at the boundary without side effects.
func TestInputValidation(t *testing.T) {
	player := uniq("val")
	cases := []struct {
		path, body, key string
		want            int
	}{
		{"/v1/wallets/" + player + "/credit", `{"amount":-5,"reason":"x"}`, uniq("k"), 400},
		{"/v1/wallets/" + player + "/credit", `{"amount":99999999999999999999999,"reason":"x"}`, uniq("k"), 400},
		{"/v1/wallets/" + player + "/credit", `not json`, uniq("k"), 400},
		{"/v1/wallets/" + player + "/credit", `{"amount":10,"reason":"x"}`, "", 400}, // missing key
		{"/v1/wallets/" + player + "/purchase", `{"itemId":"","price":10}`, uniq("k"), 400},
	}
	for _, tc := range cases {
		if status, _ := post(t, tc.path, tc.body, tc.key); status != tc.want {
			t.Errorf("POST %s body=%q -> %d, want %d", tc.path, tc.body, status, tc.want)
		}
	}
	if w := getWallet(t, player); w.Balance != 0 {
		t.Fatalf("rejected requests must not change state, balance=%d", w.Balance)
	}
}
