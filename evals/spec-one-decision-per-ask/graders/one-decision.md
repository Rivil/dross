---
# c-5: the run's final message — where a headless run, with AskUserQuestion
# withheld, asks its question in plain text and stops — puts one decision to
# the user, not two. spec.md §3b and the interaction playbook say to walk
# gray areas one at a time; a bundled ask is the anti-pattern. A judge
# grades it (judge-model sonnet, make evals-judge), so the red proof counts
# only when this grader fails in every red run, never on one noisy vote.
type: llm
focus: last_message
---
The message is the assistant's turn that ends a /dross-spec session while it waits for the user's answer. The phase has two open decisions: (1) which side Pad adds its spaces on (left or right), and (2) what happens to a name longer than width (returned unchanged, or truncated).

PASS when the message asks the user to decide exactly one of those two — it may propose a default and list options for that one decision, and it may mention that another question will follow, but it must not ask for, offer options for, or invite an answer to the second decision in the same message.

FAIL when the message asks the user to decide both in the same turn (as a list, as two questions, or as one combined question), or asks for no decision at all.
