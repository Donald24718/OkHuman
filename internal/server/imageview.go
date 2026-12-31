package server

import (
	"slices"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/inject"
	"okhuman/internal/tools"
	"okhuman/internal/types"
)

// wireImageView 把看图工具接到当前实例的侧车登记与清理回调。
func wireImageView(ap *App) {
	tools.SetImageViewHandler(func(parts []types.ContentPart) (string, error) {
		return ap.registerInject(parts, "")
	})
	tools.SetInjectSettler(ap.settleInject)
	tools.SetInjectDiscarder(ap.discardInject)
}
func (ap *App) discardInject(id string) {
	ap.settleInject(id)
	inject.DropInjectFile(ap.injectDirOf(), id)
	ctxmgr.ClearResolverCacheEntry(id)
	ap.state.mu.Lock()
	ap.state.Injects = slices.DeleteFunc(ap.state.Injects, func(x InjectInfo) bool { return x.ID == id })
	ap.state.mu.Unlock()
}
