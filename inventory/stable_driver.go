package inventory

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
)

// detachedGinContext keeps request values, including keys wrapped around
// gin.Context, while taking cancellation from a snapshot of the HTTP request
// context. database/sql watches Done/Err on another goroutine, and gin reuses
// *gin.Context after the handler returns.
type detachedGinContext struct {
	context.Context
	req context.Context
}

func (d detachedGinContext) Deadline() (time.Time, bool) {
	return d.req.Deadline()
}

func (d detachedGinContext) Done() <-chan struct{} {
	return d.req.Done()
}

func (d detachedGinContext) Err() error {
	return d.req.Err()
}

// stabilizeDBContext keeps database/sql from observing a pooled gin.Context.
// gin reuses *gin.Context after the handler returns, but database/sql watches
// the query context on another goroutine and later calls Err(). After reuse,
// Done() and Err() can describe different requests and panic.
func stabilizeDBContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	g, ok := ctx.Value(gin.ContextKey).(*gin.Context)
	if !ok || g == nil {
		return ctx
	}
	req := context.Background()
	if g.Request != nil {
		if requestCtx := g.Request.Context(); requestCtx != nil {
			req = requestCtx
		}
	}
	return detachedGinContext{Context: ctx, req: req}
}

type stableDriver struct {
	dialect.Driver
}

func wrapStableDriver(d dialect.Driver) dialect.Driver {
	if d == nil {
		return nil
	}
	return &stableDriver{Driver: d}
}

func (d *stableDriver) Exec(ctx context.Context, query string, args, v any) error {
	return d.Driver.Exec(stabilizeDBContext(ctx), query, args, v)
}

func (d *stableDriver) Query(ctx context.Context, query string, args, v any) error {
	return d.Driver.Query(stabilizeDBContext(ctx), query, args, v)
}

func (d *stableDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	tx, err := d.Driver.Tx(stabilizeDBContext(ctx))
	if err != nil {
		return nil, err
	}
	return &stableTx{Tx: tx}, nil
}

func (d *stableDriver) BeginTx(ctx context.Context, opts *entsql.TxOptions) (dialect.Tx, error) {
	drv, ok := d.Driver.(interface {
		BeginTx(context.Context, *entsql.TxOptions) (dialect.Tx, error)
	})
	if !ok {
		return nil, fmt.Errorf("Driver.BeginTx is not supported")
	}
	tx, err := drv.BeginTx(stabilizeDBContext(ctx), opts)
	if err != nil {
		return nil, err
	}
	return &stableTx{Tx: tx}, nil
}

func (d *stableDriver) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	drv, ok := d.Driver.(interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	})
	if !ok {
		return nil, fmt.Errorf("Driver.ExecContext is not supported")
	}
	return drv.ExecContext(stabilizeDBContext(ctx), query, args...)
}

func (d *stableDriver) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	drv, ok := d.Driver.(interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	})
	if !ok {
		return nil, fmt.Errorf("Driver.QueryContext is not supported")
	}
	return drv.QueryContext(stabilizeDBContext(ctx), query, args...)
}

type stableTx struct {
	dialect.Tx
}

func (tx *stableTx) Exec(ctx context.Context, query string, args, v any) error {
	return tx.Tx.Exec(stabilizeDBContext(ctx), query, args, v)
}

func (tx *stableTx) Query(ctx context.Context, query string, args, v any) error {
	return tx.Tx.Query(stabilizeDBContext(ctx), query, args, v)
}

func (tx *stableTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	drv, ok := tx.Tx.(interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	})
	if !ok {
		return nil, fmt.Errorf("Tx.ExecContext is not supported")
	}
	return drv.ExecContext(stabilizeDBContext(ctx), query, args...)
}

func (tx *stableTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	drv, ok := tx.Tx.(interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	})
	if !ok {
		return nil, fmt.Errorf("Tx.QueryContext is not supported")
	}
	return drv.QueryContext(stabilizeDBContext(ctx), query, args...)
}
