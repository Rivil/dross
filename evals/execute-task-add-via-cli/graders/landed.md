---
# c-6: the run fails unless the task landed in the plan. task-add.md checks
# only the call shape — a `dross task add --help`, or an add that errors
# (unknown criterion, missing flag), satisfies it while plan.toml is
# unchanged. This reads plan.toml after the run and requires a [[task]]'s
# title to be the scripted one, in any TOML string quoting dross may write
# (''' / " / ') — the fixture's pristine plan has only "Add Farewell".
# TestEvalsTaskAddLandedGrader runs this pattern against plan.toml after a
# real add, a --help and a failing add, with the tree-built dross. Line
# anchors are spelled (?:^|\n) … (?:\r?\n|$): the grader takes no regex
# flags, so there is no multiline mode.
type: regex
target: {source: file, path: .dross/phases/demo/plan.toml}
match: contains
---
(?:^|\n)[ \t]*title[ \t]*=[ \t]*(?:'''Print the farewell from main'''|"Print the farewell from main"|'Print the farewell from main')[ \t]*(?:\r?\n|$)
