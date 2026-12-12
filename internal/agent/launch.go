package agent

const ReviewRule = "This thread is read-only: change no files and make no commits."

// Mode is how a thread's agent may act on its work.
type Mode string

const (
	// ModeWork changes what it works on.
	ModeWork Mode = ""
	// ModeReview applies ReviewRule on every start.
	ModeReview Mode = "review"
)
