package mail

import (
	"context"

	"github.com/diegovogel/klog/internal/store"
)

// The app_settings keys of MaintainerResolverService: the address an admin
// saved, and the one an earlier send found by itself.
const (
	MaintainerSetting           = "maintainer_email"
	DiscoveredMaintainerSetting = "maintainer_email_autodiscovered"
)

// Maintainer is MaintainerResolverService::resolve: the address saved in the
// settings, else env (KLOG_MAINTAINER_EMAIL), else the discovered one while
// it is still the address of a user who may get error mail (D101). "" is no
// address. A read that fails falls through, as PHP's does: error mail is
// sent about broken databases too.
func Maintainer(ctx context.Context, q store.Querier, env string) string {
	if v, ok, err := store.Setting(ctx, q, MaintainerSetting); err == nil && ok && v != "" {
		return v
	}
	if env != "" {
		return env
	}
	v, ok, err := store.Setting(ctx, q, DiscoveredMaintainerSetting)
	if err != nil || !ok {
		return ""
	}
	if may, err := store.MayGetErrorMail(ctx, q, v); err != nil || !may {
		return ""
	}
	return v
}
