package react

import (
	"errors"

	"github.com/loomagent/loom"
)

// defaultEmptyAnswerPrompt asks again after a final round that wrote no
// answer text.
const defaultEmptyAnswerPrompt = "The previous reply contained no answer text; anything written in the reasoning is not delivered as the answer. Write the complete final answer for the user as the answer text now."

// noAnswerStarted reports a streamed final round that ended normally without
// a single answer delta, so no answer item was opened and the round can be
// asked again without retracting anything. Whitespace-only content did open
// an answer item and is not retried.
func noAnswerStarted(err error, response *loom.ChatResponse) bool {
	return errors.Is(err, loom.ErrEmptyFinalAnswer) && response != nil && response.Content == ""
}
