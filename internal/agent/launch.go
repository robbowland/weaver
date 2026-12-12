package agent

// Mode is how a thread's agent may act on its work.
type Mode string

const (
	// ModeWork changes what it works on.
	ModeWork Mode = ""
	// ModeReview reviews without changing files or committing, as its
	// prompt or work item says.
	ModeReview Mode = "review"
)
