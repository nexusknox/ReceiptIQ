// Command server runs the ReceiptIQ web application.
//
//	go run ./cmd/server
//
// Configuration comes from environment variables (see .env.example). A .env
// file in the working directory is loaded for local development; real
// environment variables take precedence.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/config"
	"github.com/nexusknox/receiptiq/internal/database"
	"github.com/nexusknox/receiptiq/internal/extract"
	"github.com/nexusknox/receiptiq/internal/handlers"
	"github.com/nexusknox/receiptiq/internal/jobs"
	"github.com/nexusknox/receiptiq/internal/logging"
	"github.com/nexusknox/receiptiq/internal/middleware"
	"github.com/nexusknox/receiptiq/internal/ocr"
	"github.com/nexusknox/receiptiq/internal/render"
	"github.com/nexusknox/receiptiq/internal/repository"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/storage"
	"github.com/nexusknox/receiptiq/migrations"
	"github.com/nexusknox/receiptiq/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	if err := config.LoadDotEnv(".env"); err != nil && !errors.Is(err, config.ErrNoEnvFile) {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := logging.New(os.Stdout, cfg.App.LogLevel, cfg.App.IsProduction())
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, database.Options{
		DSN:          cfg.DB.URL,
		MaxOpenConns: cfg.DB.MaxOpenConns,
		MaxIdleConns: cfg.DB.MaxIdleConns,
	})
	if err != nil {
		return err
	}
	defer db.Close()

	if err := database.CheckSchema(ctx, db, migrations.FS); err != nil {
		return err
	}

	// Wire dependencies explicitly: repositories -> services -> handlers.
	hasher, err := auth.NewPasswordHasher(auth.DefaultBcryptCost)
	if err != nil {
		return err
	}
	csrfSigner, err := auth.NewCSRF(cfg.Session.Secret)
	if err != nil {
		return err
	}
	renderer, err := render.New(web.Templates(), logger)
	if err != nil {
		return err
	}

	users := repository.NewUserRepository(db)
	sessions := repository.NewSessionRepository(db)
	authSvc := service.NewAuthService(users, sessions, hasher, cfg.Session.Duration, logger)
	accountSvc := service.NewAccountService(users, sessions, hasher, logger)

	files, err := storage.NewLocal(cfg.Storage.ReceiptPath)
	if err != nil {
		return err
	}
	receipts := repository.NewReceiptRepository(db)
	receiptSvc := service.NewReceiptService(receipts, repository.NewReceiptTextRepository(db), files, cfg.Storage.MaxUploadBytes, logger)

	// Text extraction: Tesseract for images and scanned pages, the PDF
	// text layer otherwise. A missing Tesseract is not fatal.
	tesseract := ocr.NewTesseract(ocr.Config{
		Path:     cfg.OCR.TesseractPath,
		Language: cfg.OCR.Language,
		Timeout:  cfg.OCR.Timeout,
	}, logger)
	checkTesseract(ctx, tesseract, logger)
	procSvc, err := service.NewProcessingService(repository.NewProcessingRepository(db), files,
		extract.New(tesseract, extract.Limits{}), service.ProcessingOptions{
			Timeout:     cfg.Processing.Timeout,
			MaxRetries:  cfg.Processing.MaxRetries,
			OCRLanguage: cfg.OCR.Language,
		}, logger)
	if err != nil {
		return err
	}
	workers := jobs.NewProcessingWorkers(procSvc, cfg.Processing.Workers, cfg.Processing.PollInterval, logger)
	receiptSvc.SetQueueNotifier(workers.Notify)

	var h *handlers.Handlers
	csrf := middleware.NewCSRF(csrfSigner, cfg.App.IsProduction(), handlers.UploadRequestLimit(cfg.Storage.MaxUploadBytes), logger,
		func(w http.ResponseWriter, r *http.Request) { h.CSRFFailed(w, r) })
	h = handlers.New(handlers.Deps{
		Auth:           authSvc,
		Account:        accountSvc,
		Receipts:       receiptSvc,
		Renderer:       renderer,
		Cookie:         middleware.SessionCookie{Name: cfg.Session.CookieName, Secure: cfg.App.IsProduction()},
		CSRF:           csrf,
		Logger:         logger,
		DB:             db,
		Production:     cfg.App.IsProduction(),
		MaxUploadBytes: cfg.Storage.MaxUploadBytes,
	})
	csrf.OnBodyTooLarge(h.BodyTooLarge)

	scheduler := jobs.NewScheduler(logger)
	scheduler.Add(jobs.SessionCleanupTask(authSvc, cfg.Session.CleanupInterval, logger))
	scheduler.Add(jobs.StaleReceiptRecoveryTask(procSvc, 5*time.Minute, workers.Notify))
	scheduler.Start(ctx)
	workers.Start(ctx)

	srv := &http.Server{
		Addr:              cfg.App.Addr(),
		Handler:           h.Routes(web.Static()),
		ReadHeaderTimeout: 5 * time.Second,
		// Long enough for a maximum-size upload on a slow connection;
		// ReadHeaderTimeout still cuts off slow-header clients quickly.
		ReadTimeout:    2 * time.Minute,
		WriteTimeout:   2 * time.Minute,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 1 << 20,
		ErrorLog:       slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("server starting", "addr", srv.Addr, "env", cfg.App.Env, "base_url", cfg.App.BaseURL,
			"receipt_storage", files.Root(), "max_upload", service.FormatBytes(cfg.Storage.MaxUploadBytes),
			"processing_workers", cfg.Processing.Workers)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	scheduler.Wait()
	workers.Wait()
	logger.Info("server stopped")
	return nil
}

// checkTesseract logs whether OCR is usable. The server starts either way:
// without Tesseract, text PDFs are still processed and image receipts fail
// with a message telling the user to install it and retry.
func checkTesseract(ctx context.Context, t *ocr.Tesseract, logger *slog.Logger) {
	path, err := t.Locate()
	if err != nil {
		logger.Warn("Tesseract OCR not found: image receipts and scanned PDFs cannot be read until it is installed "+
			"(install it or set TESSERACT_PATH; see README)", "err", err)
		return
	}
	version, err := t.Version(ctx)
	if err != nil {
		logger.Warn("Tesseract OCR found but not working", "path", path, "err", err)
		return
	}
	langs, err := t.Languages(ctx)
	if err != nil {
		logger.Warn("could not list Tesseract languages", "path", path, "err", err)
	} else if missing := t.MissingLanguages(langs); len(missing) > 0 {
		logger.Warn("Tesseract language data missing: OCR will fail until it is installed",
			"missing", missing, "installed", langs, "OCR_LANGUAGE", t.Language())
	}
	logger.Info("Tesseract OCR ready", "path", path, "version", version, "language", t.Language())
}
