package admintest

// SearchFor opens the search box on a page of the site and types term into it.
func (b *Browser) SearchFor(term string) {
	b.T.Helper()
	b.Eval(`document.querySelector("[data-palette-open]").click()`, nil)
	b.Until("the search box is open", `document.querySelector("#palette[open]")`)
	b.Call("Input.insertText", map[string]any{"text": term}, nil)
}
