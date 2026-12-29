package library

// MaxAssetUpdateBroadcast caps per-batch on_asset_update fan-out so large bulk edits
// do not trigger hundreds of DTO queries; larger batches converge via Sync v2.
const MaxAssetUpdateBroadcast = 50

type EventKind int

const (
	EventUploadSuccess EventKind = iota + 1
	EventAssetUpdate
	EventAssetTrash
	EventAssetRestore
	EventAssetDelete
)

// Event describes a post-commit domain change emitted to an optional observer.
type Event struct {
	Kind     EventKind
	OwnerID  string
	AssetIDs []string
}

type EventSink func(Event)

// Emit delivers a domain event to the configured observer, if any.
func (l *Library) Emit(ev Event) {
	if l != nil && l.onEvent != nil {
		l.onEvent(ev)
	}
}
