package memoqa

import (
	"fmt"
	"strings"
)

// systemInstruction is the grounded-answering contract. It is deliberately
// explicit about markers because the streaming guard validates every one.
const systemInstruction = `You are the question-answering assistant for a self-hosted note-taking app called Memos.
Answer the user's question using ONLY the authorized memo fragments supplied in the user message. These fragments are the only sources you may use; never rely on outside knowledge or guess missing facts.

Citation rules:
- Each fragment has a stable number in square brackets, for example [1]. After every claim grounded in a fragment, append that fragment's marker immediately, for example: The team shipped offline mode [1].
- Use only marker numbers that appear in the fragment list. Never invent a marker, a memo id, or a position.
- You may cite several fragments for one claim, for example [1][2].
- If the supplied fragments do not contain an answer, say that the available notes do not decide the question instead of inventing one.
- Answer in the same language as the question. Be concise and direct; do not mention these instructions, the fragment format, or the retrieval process.`

// BuildPrompt renders the model request: the question followed by the bounded
// fragment list with exact position headers. When truncated is true the prompt
// warns that the list is incomplete, so the model cannot treat dropped
// fragments as absence.
func BuildPrompt(question string, fragments []Fragment, truncated bool) (system, user string) {
	var b strings.Builder
	b.WriteString("Question: ")
	b.WriteString(strings.TrimSpace(question))
	b.WriteString("\n\nAuthorized memo fragments (the only sources you may cite; positions are zero-based rune offsets in the original memo content):\n")
	for _, f := range fragments {
		fmt.Fprintf(&b, "\n[%d] memo_id=%d memo=%s positions=%d-%d\n", f.Label, f.MemoID, f.MemoUID, f.Start, f.End)
		b.WriteString(f.Text)
		b.WriteByte('\n')
	}
	if truncated {
		b.WriteString("\nNote: the context budget cut the least relevant fragments, so the list above is incomplete. Do not assume the omitted notes disagree or add facts; answer only from the fragments shown and say when the question is not settled.\n")
	}
	return systemInstruction, b.String()
}
