// Package app holds the shared dependencies passed to every domain module.
package app

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/apubd24/racetalk/backend/internal/config"
	"github.com/apubd24/racetalk/backend/internal/notify"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Deps struct {
	DB     *pgxpool.Pool
	Cfg    *config.Config
	Sealer *security.Sealer
	Notify notify.Notifier
}
