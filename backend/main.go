package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/lib/pq"
)

// Todo represents a single todo item.
type Todo struct {
	ID        int    `json:"id"`
	Task      string `json:"task"`
	Completed bool   `json:"completed"`
}

var db *sql.DB
var passwordSource string // track where the DB password came from

func main() {
	// ── Configuration from environment ──────────────────────────────────
	port := envOrDefault("PORT", "8080")
	dbHost := envOrDefault("DB_HOST", "localhost")
	dbPort := envOrDefault("DB_PORT", "5432")
	dbUser := envOrDefault("DB_USER", "postgres")
	dbPass := getDBPassword()
	dbName := envOrDefault("DB_NAME", "todo_db")

	dsn := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=disable",
		dbHost, dbPort, dbUser, dbPass, dbName,
	)

	// ── Database connection ────────────────────────────────────────────
	var err error
	db, err = sql.Open("postgres", dsn)
	if err != nil {
		slog.Error("failed to open database", "error", err)
		os.Exit(1)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	// Retry connecting — the DB pod may start after the backend.
	for i := 0; i < 30; i++ {
		if err = db.Ping(); err == nil {
			break
		}
		slog.Warn("waiting for database...", "attempt", i+1, "error", err)
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		slog.Error("could not connect to database after retries", "error", err)
		slog.Error("HINT: if you see 'password authentication failed', check if Vault is injecting the secret",
			"passwordSource", passwordSource)
		os.Exit(1)
	}
	slog.Info("connected to database")

	initDB()

	// ── HTTP routes ────────────────────────────────────────────────────
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/liveness", livenessHandler)
	mux.HandleFunc("GET /health/readiness", readinessHandler)
	mux.HandleFunc("GET /health/status", statusHandler)
	mux.HandleFunc("GET /todos", listTodosHandler)
	mux.HandleFunc("POST /todos", createTodoHandler)
	mux.HandleFunc("DELETE /todos/{id}", deleteTodoHandler)
	mux.HandleFunc("PATCH /todos/{id}", toggleTodoHandler)

	handler := corsMiddleware(loggingMiddleware(mux))

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// ── Start server ───────────────────────────────────────────────────
	go func() {
		slog.Info("backend running", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	// ── Graceful shutdown ──────────────────────────────────────────────
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	sig := <-quit
	slog.Info("shutting down", "signal", sig)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("server forced to shutdown", "error", err)
	}
	db.Close()
	slog.Info("server stopped")
}

// ── Database initialisation ────────────────────────────────────────────────

func initDB() {
	query := `
		CREATE TABLE IF NOT EXISTS todos (
			id SERIAL PRIMARY KEY,
			task TEXT NOT NULL,
			completed BOOLEAN DEFAULT FALSE
		)`
	if _, err := db.Exec(query); err != nil {
		slog.Error("error initialising database", "error", err)
	} else {
		slog.Info("database initialised")
	}
}

// ── Handlers ───────────────────────────────────────────────────────────────

func livenessHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "Alive")
}

func readinessHandler(w http.ResponseWriter, _ *http.Request) {
	if err := db.Ping(); err != nil {
		slog.Error("readiness check failed", "error", err)
		http.Error(w, "Not Ready", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "Ready")
}

func statusHandler(w http.ResponseWriter, _ *http.Request) {
	dbOK := "connected"
	if err := db.Ping(); err != nil {
		dbOK = fmt.Sprintf("error: %v", err)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"passwordSource": passwordSource,
		"database":       dbOK,
	})
}

func listTodosHandler(w http.ResponseWriter, _ *http.Request) {
	rows, err := db.Query("SELECT id, task, completed FROM todos ORDER BY id ASC")
	if err != nil {
		slog.Error("query error", "error", err, "passwordSource", passwordSource)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"error":          fmt.Sprintf("Database error: %v", err),
			"passwordSource": passwordSource,
		})
		return
	}
	defer rows.Close()

	todos := []Todo{}
	for rows.Next() {
		var t Todo
		if err := rows.Scan(&t.ID, &t.Task, &t.Completed); err != nil {
			slog.Error("scan error", "error", err)
			http.Error(w, "Server Error", http.StatusInternalServerError)
			return
		}
		todos = append(todos, t)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(todos)
}

func createTodoHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Task string `json:"task"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Task) == "" {
		http.Error(w, "Bad Request: task is required", http.StatusBadRequest)
		return
	}

	var t Todo
	err := db.QueryRow(
		"INSERT INTO todos (task) VALUES ($1) RETURNING id, task, completed", body.Task,
	).Scan(&t.ID, &t.Task, &t.Completed)
	if err != nil {
		slog.Error("insert error", "error", err)
		http.Error(w, "Server Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(t)
}

func deleteTodoHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "Bad Request: invalid id", http.StatusBadRequest)
		return
	}

	result, err := db.Exec("DELETE FROM todos WHERE id = $1", id)
	if err != nil {
		slog.Error("delete error", "error", err)
		http.Error(w, "Server Error", http.StatusInternalServerError)
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func toggleTodoHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "Bad Request: invalid id", http.StatusBadRequest)
		return
	}

	var t Todo
	err = db.QueryRow(
		"UPDATE todos SET completed = NOT completed WHERE id = $1 RETURNING id, task, completed", id,
	).Scan(&t.ID, &t.Task, &t.Completed)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Not Found", http.StatusNotFound)
		} else {
			slog.Error("toggle error", "error", err)
			http.Error(w, "Server Error", http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(t)
}

// ── Middleware ──────────────────────────────────────────────────────────────

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"duration", time.Since(start),
		)
	})
}

// ── Helpers ────────────────────────────────────────────────────────────────

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
func getDBPassword() string {
	// 1. Try reading from Vault injected file
	content, err := os.ReadFile("/vault/secrets/db-creds")
	if err == nil {
		passwordSource = "VAULT_FILE"
		slog.Info("✅ password source: VAULT FILE (/vault/secrets/db-creds)")
		return strings.TrimSpace(string(content))
	}
	slog.Warn("vault secret file not found, falling back to env var", "error", err)

	// 2. Fallback to Env Var (with intentionally WRONG default)
	password := envOrDefault("DB_PASSWORD", "WRONG_PASSWORD_VAULT_NOT_CONFIGURED")
	if password == "WRONG_PASSWORD_VAULT_NOT_CONFIGURED" {
		passwordSource = "HARDCODED_FALLBACK_WRONG"
		slog.Warn("❌ password source: HARDCODED FALLBACK (INTENTIONALLY WRONG — Vault not configured)")
	} else {
		passwordSource = "K8S_SECRET_ENV_VAR"
		slog.Info("⚠️  password source: DB_PASSWORD env var (K8s Secret)")
	}
	return password
}
