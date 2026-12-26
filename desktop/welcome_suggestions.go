package main

// An empty array selects Welcome's localized static examples. Never expose
// suggestions from an older profile cache, even when it is still fresh.
func (a *App) GetWelcomeSuggestions() []string {
	return []string{}
}

// Startup still calls this hook. No timer, session scan or inference is needed.
func (a *App) runWelcomeSuggestionScheduler() {}
