package cmd

import (
	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/rigref"
	"github.com/dmihalcik-virtru/wgo/models"
)

// resolveRigRef identifies the rig a workspace belongs to, for `wgo .` and the
// statusline. Returns nil for ordinary branch work.
func resolveRigRef(wsRoot string) *models.RigRef {
	cfg := config.Get()
	if cfg == nil {
		return nil
	}
	return rigref.ResolveRef(cfg.Rig.Dir, wsRoot)
}

// rigRefIn is resolveRigRef against an explicit rig.dir.
func rigRefIn(rigDir, wsRoot string) *models.RigRef {
	return rigref.ResolveRef(rigDir, wsRoot)
}

// rigRefLabel renders a rig reference as "<name>@<pin>", or just the name when
// the pin is unknown.
func rigRefLabel(r models.RigRef) string {
	return rigref.Label(r)
}
