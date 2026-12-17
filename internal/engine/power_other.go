//go:build !linux

package engine

// SyncDisks no-op su piattaforme non Linux (usato solo per verifiche compilazione su Windows).
func SyncDisks() {}

// PowerOffSystem no-op su piattaforme non Linux.
func PowerOffSystem() error { return nil }

// RebootSystem no-op su piattaforme non Linux.
func RebootSystem() error { return nil }
