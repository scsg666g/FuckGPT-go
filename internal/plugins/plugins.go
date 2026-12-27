// Package plugins is the blank-import aggregator for domain packages so their
// init() hooks register routes and background services.
package plugins

import (
	_ "fuckgpt-go/internal/accounts"
	_ "fuckgpt-go/internal/kaikaimail"
	_ "fuckgpt-go/internal/kakaopipe"
	_ "fuckgpt-go/internal/lifecycle"
	_ "fuckgpt-go/internal/mailboxes"
	_ "fuckgpt-go/internal/platforms"
	_ "fuckgpt-go/internal/providers"
	_ "fuckgpt-go/internal/tasks"
	_ "fuckgpt-go/internal/workflows"
)
