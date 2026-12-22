package gotd

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

// traceMiddleware logs the type, duration and error of every request.
func traceMiddleware(app *app) telegram.MiddlewareFunc {
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			start := time.Now()
			err := next.Invoke(ctx, input, output)
			elapsed := time.Since(start).Round(time.Millisecond)

			app.Gateway.Log.Debug("telegram/app.invoke",
				slog.Int("app_id", app.apiId),
				slog.String("request", fmt.Sprintf("%T", input)),
				slog.Duration("elapsed", elapsed),
				slog.Any("error", err),
			)

			return err
		}
	}
}
