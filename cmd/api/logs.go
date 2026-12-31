package main

import (
	"log/slog"
	"os"

	"lockin-api/internal/config"
)

// setUpLogs makes log entries JSON on Cloud Run, with the field names Cloud Logging reads.
func setUpLogs() {
	if !config.OnCloudRun(os.Getenv) {
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) > 0 {
			return a
		}
		switch a.Key {
		case slog.MessageKey:
			a.Key = "message"
		case slog.LevelKey:
			a.Key = "severity"
			if a.Value.String() == slog.LevelWarn.String() {
				a.Value = slog.StringValue("WARNING")
			}
		}
		return a
	}})))
	// What still goes through log is log.Fatal.
	slog.SetLogLoggerLevel(slog.LevelError)
}
