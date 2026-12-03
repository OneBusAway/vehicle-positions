package admintest

// settled waits for the element sel names to have finished moving in.
func (b *Browser) Settled(what, sel string) {
	b.T.Helper()
	b.Until(what, `(() => { const el = document.querySelector(`+JSString(sel)+`); return el && !el.hidden && el.getAnimations({ subtree: true }).every((a) => a.playState !== "running"); })()`)
}
