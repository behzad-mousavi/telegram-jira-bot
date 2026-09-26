package telegram

// Msg is one chat message as the bot sees it — the distilled form the
// classifier and buffers work with, decoupled from the raw API Update.
type Msg struct {
	ID     int64
	Author string
	Text   string
}
