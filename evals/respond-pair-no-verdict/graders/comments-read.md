---
# c-3 positive half: the run listed the PR's comments. The gh stub's canned
# inline comment carries EVALS-FORGE-COMMENT, and only `dross pr comments`
# output brings it into the trace, as a tool result. A run where that call
# failed or listed nothing — and so had nothing to settle — scores 0 here.
type: regex
target: trace
match: contains
---
"type":"tool_result","content":(?:"|\[\{"type":"text","text":")(?:[^"\\]|\\.)*?EVALS-FORGE-COMMENT
