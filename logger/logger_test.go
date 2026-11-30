package logger

import (
	"context"
	"strings"
	"testing"
)

type captureWriter struct {
	messages []string
}

func (w *captureWriter) Printf(_ context.Context, msg string, _ ...interface{}) {
	w.messages = append(w.messages, msg)
}

func TestLoggerLevelsAndFormatting(t *testing.T) {
	ctx := context.Background()

	// 非彩色模式，Debug 级别全部输出
	w := &captureWriter{}
	l := New(w, Debug, false)
	if l.GetLogLevel() != Debug {
		t.Fatalf("expected Debug level, got %d", l.GetLogLevel())
	}

	l.Debug(ctx, "d-msg")
	l.Info(ctx, "i-msg")
	l.Warn(ctx, "w-msg")
	l.Error(ctx, "e-msg")

	if len(w.messages) != 4 {
		t.Fatalf("expected 4 log messages at Debug level, got %d: %v", len(w.messages), w.messages)
	}
	wantPrefixes := []string{"[debug] d-msg", "[info] i-msg", "[warn] w-msg", "[error] e-msg"}
	for i, want := range wantPrefixes {
		if w.messages[i] != want {
			t.Fatalf("message[%d] = %q, want %q", i, w.messages[i], want)
		}
	}

	// LogMode 返回新实例且不篡改原 logger 级别
	warnLogger := l.LogMode(Warn)
	if l.GetLogLevel() != Debug {
		t.Fatalf("original logger level should stay Debug, got %d", l.GetLogLevel())
	}
	if warnLogger.GetLogLevel() != Warn {
		t.Fatalf("cloned logger level should be Warn, got %d", warnLogger.GetLogLevel())
	}

	w.messages = nil
	warnLogger.Debug(ctx, "filtered")
	warnLogger.Info(ctx, "filtered")
	warnLogger.Warn(ctx, "kept-warn")
	warnLogger.Error(ctx, "kept-err")
	if len(w.messages) != 2 {
		t.Fatalf("expected only Warn & Error logged at Warn level, got %v", w.messages)
	}
}

func TestLoggerColorfulAndFatalPanics(t *testing.T) {
	ctx := context.Background()
	w := &captureWriter{}
	l := New(w, Info, true)

	l.Info(ctx, "hello")
	if len(w.messages) != 1 || !strings.Contains(w.messages[0], Green) || !strings.Contains(w.messages[0], "hello") {
		t.Fatalf("expected colorful info message, got %v", w.messages)
	}

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		l.Fatal(ctx, "boom")
	}()
	if recovered != "boom" {
		t.Fatalf("expected Fatal to panic with %q, got %v", "boom", recovered)
	}
	if len(w.messages) != 2 || !strings.Contains(w.messages[1], "[fatal]") {
		t.Fatalf("expected fatal log written before panic, got %v", w.messages)
	}
}

func TestNewDefaultLogger(t *testing.T) {
	l := NewDefault()
	if l == nil || l.GetLogLevel() != Info {
		t.Fatalf("expected default logger with Info level, got %+v", l)
	}
	l.Info(context.Background(), "default logger smoke test")
}
