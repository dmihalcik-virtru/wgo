package opencode

import "embed"

// Assets are the runtime files installed by wgo setup opencode.
//
//go:embed plugins/wgo/index.ts plugins/wgo/jj.ts plugins/wgo/rpc.ts plugins/wgo/tui.tsx plugins/wgo/gui-experimental.cjs commands/*.md
var Assets embed.FS
