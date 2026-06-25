// Command coinkeep runs the durable game-economy HTTP service.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/vashkar-vicky/coinkeep/internal/api"
	"github.com/vashkar-vicky/coinkeep/internal/store"
)

func main() {
	dsn := resolveDSN()
	addr := listenAddr()
	rewardAmount := envInt("ECONOMY_REWARD_AMOUNT", 100)
	corsOrigins := splitCSV(env("ECONOMY_CORS_ORIGINS", "*"))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, dsn, rewardAmount)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer st.Close()

	if err := st.Migrate(ctx); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           api.NewServer(st, corsOrigins).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("coinkeep listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

// resolveDSN builds the MySQL DSN. A full ECONOMY_DSN wins if set (e.g. a managed
// DB connection string); otherwise it is assembled from discrete env vars. Using
// the driver's Config builder ensures passwords with special characters are
// escaped correctly.
func resolveDSN() string {
	if v := os.Getenv("ECONOMY_DSN"); v != "" {
		return v
	}
	cfg := mysql.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = env("ECONOMY_DB_HOST", "127.0.0.1") + ":" + env("ECONOMY_DB_PORT", "3306")
	cfg.User = env("ECONOMY_DB_USER", "coin")
	cfg.Passwd = env("ECONOMY_DB_PASSWORD", "coinpw")
	cfg.DBName = env("ECONOMY_DB_NAME", "coinkeep")
	cfg.ParseTime = true
	return cfg.FormatDSN()
}

// listenAddr resolves the bind address: ECONOMY_ADDR wins, else :$PORT (set by
// many PaaS hosts), else :8080.
func listenAddr() string {
	if v := os.Getenv("ECONOMY_ADDR"); v != "" {
		return v
	}
	if p := os.Getenv("PORT"); p != "" {
		return ":" + p
	}
	return ":8080"
}

// splitCSV turns "a, b ,c" into ["a","b","c"], dropping blanks.
func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return def
}
