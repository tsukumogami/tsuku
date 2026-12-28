#!/usr/bin/env bash
set -uo pipefail

# Proves mermaid.sh gives the right answer however long the text it tests is.
#
# The check once piped each text into grep -q. grep -q stops at its first match, a writer
# with text left then died of SIGPIPE, and pipefail reported the match as a miss (#2901).
# Each "long" case puts the match first and far more text than a pipe holds behind it, so
# the old form failed it on every run. Where a miss could both hide a finding and invent
# one, both are here.
#
# mermaid.sh runs as a copy in a scratch folder, beside stand-ins for the two scripts it
# calls, and with a stand-in `gh` on PATH. Nothing here reaches GitHub.

CHECKS="$(cd "$(dirname "$0")" && pwd)"
SCRATCH=$(mktemp -d)
trap 'rm -rf "$SCRATCH"' EXIT

pass=0; fail=0
report() {  # report <outcome> <name> [detail]
  case "$1" in
    PASS) pass=$((pass + 1)); echo "  [PASS] $2" ;;
    FAIL) fail=$((fail + 1)); echo "  [FAIL] $2${3:+ -- $3}" >&2 ;;
  esac
}

mkdir -p "$SCRATCH/checks" "$SCRATCH/bin"
cp "$CHECKS/mermaid.sh" "$CHECKS/common.sh" "$SCRATCH/checks/"
cat > "$SCRATCH/extract-design-issues.sh" <<'STUB'
#!/usr/bin/env bash
cat "$STUB_DIR/table.json"
STUB
cat > "$SCRATCH/extract-closing-issues.sh" <<'STUB'
#!/usr/bin/env bash
cat "$STUB_DIR/closing.json"
STUB
cat > "$SCRATCH/bin/gh" <<'STUB'
#!/usr/bin/env bash
case "$1 $2" in
  "repo view") echo owner/repo ;;
  "issue view") cat "$STUB_DIR/issue.json" ;;
  *) echo "stand-in gh: unexpected call: $*" >&2; exit 99 ;;
esac
STUB
chmod +x "$SCRATCH/extract-design-issues.sh" "$SCRATCH/extract-closing-issues.sh" "$SCRATCH/bin/gh"

# table <issue>... , closing <issue>... : what the two extractors answer. The numbers are
# JSON strings, so that jq prints a very long one as it stands. An answer that can't be
# written ends the test: a case run without it would prove nothing.
unwritten() { echo "mermaid self-test: a stand-in's answer could not be written" >&2; exit 1; }
table() { jq -n '{milestones: [{entries: [$ARGS.positional[] | {type: "issue", number: .}]}]}' --args "$@" > "$SCRATCH/table.json" || unwritten; }
closing() { jq -n '$ARGS.positional' --args "$@" > "$SCRATCH/closing.json" || unwritten; }

# doc <diagram line>... : writes a Planned document holding the diagram
doc() {
  {
    printf '%s\n' '---' 'status: Planned' '---' '' '## Implementation Issues' '' '```mermaid'
    printf '%s\n' "$@"
    printf '%s\n' '```' '' '**Legend**: Green = done'
  } > "$SCRATCH/doc.md"
}

# expect <name> <rules it must report, in order and separated by spaces, or clean> <option>...
# A rule reported that isn't named fails the case, as does a named one that's missing.
expect() {
  local name="$1" want="$2" out rc got want_rc=1; shift 2
  if [ "$want" = clean ]; then want=""; want_rc=0; fi
  out=$(STUB_DIR="$SCRATCH" PATH="$SCRATCH/bin:$PATH" \
        bash "$SCRATCH/checks/mermaid.sh" "$@" "$SCRATCH/doc.md" 2>&1); rc=$?
  out=$(sed -E 's/0{40,}/0../g' <<< "$out")
  got=$(sed -nE 's/^\[FAIL\] .*: (MM[0-9]+[a-z]?): .*/\1/p' <<< "$out" | tr '\n' ' ')
  got="${got% }"
  if [ "$rc" -eq "$want_rc" ] && [ "$got" = "$want" ]; then
    report PASS "$name"
  else
    report FAIL "$name" "exit $rc, reported '${got:-nothing}', wanted '${want:-nothing}'; $HINT $out"
  fi
}

echo "mermaid self-test:"
HINT=""
table 1; closing

echo "Short diagrams"
doc 'graph TD' '    I1["one"]' '    I1 --> M2["two"]' '    classDef done fill:#c8e6c9' '    class I1,M2 done'
expect "a good diagram is clean" clean --skip-status-check
doc 'graph' '    I1["one"]' '    class I1 done'
expect "a missing direction" "MM02" --skip-status-check
doc 'graph LR' '    subgraph Group["g"]' '    I1["one"] ' '    I1 --> M2' '    end' '    class I1,M2 done'
expect "an edge inside a subgraph" "MM03" --skip-status-check
doc 'graph LR' '    subgraph Group["g"]' '    I1["one"]' '    end' '    I1 --> M2' '    class I1,M2 done'
expect "an edge after a subgraph" clean --skip-status-check
doc 'graph LR' '    class I1,M2 done' '    I1 --> M2'
expect "a class before an edge" "MM04" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 finished'
expect "an unknown class" "MM05" --skip-status-check
doc 'graph LR' '    I1["one"]' '    classDef done fill:#000000' '    class I1 done'
expect "a wrong class color" "MM12" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 done' '    style Group fill:#000000,stroke:#111111'
expect "wrong subgraph colors" "MM13 MM13" --skip-status-check
doc 'graph LR' '    I2["two"]' '    Other["x"]' '    class I3 done'
expect "a wrong name, a missing and an orphan node, no class" "MM10 MM06 MM09 MM09 MM11" --skip-status-check

# A Linux pipe holds 65,536 characters by default and grep reads less than 100,000 at a
# time. One argument can hold 131,071, and the check passes each node's name as one.
echo "Long texts"
HINT="pipefail can report a match as a miss (#2901):"
ZEROS=$(printf '%0120000d' 0)
FILLER="$ZEROS$ZEROS$ZEROS"

doc 'flowchart LR' '    I1["one"]' "    %% $FILLER" '    class I1 done'
expect "long, flowchart on top is reported" "MM01" --skip-status-check

doc 'graph LR' '    subgraph M5["m"]' '    I1["one"]' '    end' "    subgraph Z$FILLER" '    end' '    class I1 done'
expect "long, a subgraph named M5 is not taken for a node" clean --skip-status-check
doc 'graph LR' '    subgraph Group["g"]' '    I1["one"]' '    end' "    subgraph Z$FILLER" '    end' '    class I1 done'
expect "long, a subgraph's name is not a badly named node" clean --skip-status-check

table 1 "2$ZEROS" "3$ZEROS" "4$ZEROS"
doc 'graph LR' '    I1["one"]' "    class I1,I2$ZEROS,I3$ZEROS,I4$ZEROS done"
expect "long, the first issue is found in table, diagram and classes" clean --skip-status-check
table 1

closing 1 "2$ZEROS" "3$ZEROS" "4$ZEROS"
issue() {  # issue <state> <label>... : what GitHub says of every issue
  local state="$1"; shift
  jq -n --arg state "$state" '{state: $state, labels: [$ARGS.positional[] | {name: .}]}' --args "$@" > "$SCRATCH/issue.json" || unwritten
}
issue OPEN
printf '{"I1": {"state": "OPEN"}}\n' > "$SCRATCH/state.json"
for source in "a state file" "GitHub"; do
  options=(--pr 7)
  if [ "$source" = "a state file" ]; then options+=(--github-state "$SCRATCH/state.json"); fi
  doc 'graph LR' '    I1["one"]' '    class I1 done'
  expect "long, an issue the pull request closes may be done ($source)" clean "${options[@]}"
  doc 'graph LR' '    I1["one"]' '    class I1 ready'
  expect "long, an issue the pull request closes must be done ($source)" "MM15" "${options[@]}"
done
closing

# label, the class it asks for, the rule for a missing class, the rule for a missing label
LABELS="needs-design needsDesign MM16a MM16b
needs-prd needsPrd MM16e MM16f
needs-spike needsSpike MM16g MM16h
needs-decision needsDecision MM16i MM16j
tracks-design tracksDesign MM16c MM16d
tracks-plan tracksPlan MM16k MM16l"

while read -r label class no_class no_label; do
  issue OPEN "$label" "a$ZEROS" "b$ZEROS" "c$ZEROS"
  doc 'graph LR' '    I1["one"]' '    class I1 ready'
  expect "long, label $label asks for its class" "$no_class" --pr 7
  # A tracks- class also needs a child row (MM21), which has nothing to do with labels.
  child=""; if [[ "$class" == tracks* ]]; then child="MM21"; fi
  doc 'graph LR' '    I1["one"]' "    class I1 $class"
  expect "long, class $class has its label" "${child:-clean}" --pr 7
  HINT=""
  issue OPEN "$label-x" "x-$label"
  expect "a label that only contains $label doesn't count" "$no_label${child:+ $child}" --pr 7
  HINT="pipefail can report a match as a miss (#2901):"
done <<< "$LABELS"

echo "Label answers jq can't read"
HINT=""
doc 'graph LR' '    I1["one"]' '    class I1 needsDesign'
printf '{"state": "OPEN"}\n' > "$SCRATCH/issue.json"
expect "no labels field counts as no label" "MM16b" --pr 7
printf '{"state": "OPEN", "labels": [{"name": "needs-design"}, "x"]}\n' > "$SCRATCH/issue.json"
expect "labels jq fails on count as no label" "MM16b" --pr 7

# says <name> <text the messages must hold> <option>...
says() {
  local name="$1" text="$2" out; shift 2
  out=$(STUB_DIR="$SCRATCH" PATH="$SCRATCH/bin:$PATH" \
        bash "$SCRATCH/checks/mermaid.sh" "$@" "$SCRATCH/doc.md" 2>&1)
  if [[ "$out" == *"$text"* ]]; then report PASS "$name"; else
    report FAIL "$name" "not said: $text; $HINT ${out:0:300}"
  fi
}

# chain <even number> : one line with that many edges and one more, from I1 to I2
chain() {
  local pairs
  printf -v pairs '%*s' "$(($1 / 2))" ''
  printf '    I1 --> I2%s' "${pairs// / --> I1 --> I2}"
}

# An assignment whose pipeline fails ends mermaid.sh under set -e: nothing says why, and no
# later rule is checked. Each case names a rule that comes after the place it stopped at.
echo "Diagrams that once ended the script"
HINT="the script stops there, with no rule named (#2902):"

doc 'graph LR' '    I1["one"]' '    I1 --> M2'
expect "no class line at all" "MM11 MM11" --skip-status-check

doc 'graph LR' '    subgraph Group["g"]' '    I1["one"] --> M2' '    end' '    class I1 done'
expect "an edge from a labelled node in a subgraph" "MM03 MM11" --skip-status-check
says "an edge from a labelled node is shown whole" "'I1[\"one\"] --> M2'" --skip-status-check
doc 'graph LR' '    subgraph Group["g"]' '    I1["one"]' '    I1 --> M2["two"]' '    end' '    class I1,M2 done'
says "an edge between plain names is shown alone" "'I1 --> M2'" --skip-status-check

doc 'graph LR' '    subgraph Group["g"]' '    I1["one"]' '    -->' '    end' '    class I1 done'
expect "an arrow with no nodes in a subgraph" "MM03" --skip-status-check

# The script takes the first match of a line with head -1, which leaves after one line. The
# grep before it died of SIGPIPE when it still had more to write than a pipe holds (65,536
# characters). 30,000 edges make it write 90,000 or more, so the old script always stopped.
table 1 2
doc 'graph LR' '    subgraph Group["g"]' "$(chain 30000)" '    end' '    class I1 done'
expect "30,000 edges on a line in a subgraph" "MM03 MM11" --skip-status-check
printf '{"I1": {"state": "OPEN"}, "I2": {"state": "OPEN"}}\n' > "$SCRATCH/state.json"
doc 'graph LR' "$(chain 30000)" '    class I1 ready' '    class I2 blocked'
expect "30,000 edges on a line, nothing wrong" clean --github-state "$SCRATCH/state.json"
doc 'graph LR' "$(chain 30000)" '    class I1 ready' '    class I2 ready'
expect "30,000 edges on a line, a blocked node marked ready" "MM18" --github-state "$SCRATCH/state.json"
table 1

# The class name was once part of a sed pattern, which these three break
printf '{"I1": {"state": "CLOSED"}}\n' > "$SCRATCH/state.json"
for class in 'a/b' '[x' '*'; do
  doc 'graph LR' '    I1["one"]' "    class I1 $class"
  expect "class name $class, the GitHub state is still checked" "MM05 MM11 MM15" --github-state "$SCRATCH/state.json"
  printf '%s\n' '| [#1: one](u/1) | None |' '| ^_Child: [DESIGN-c.md](c.md)_ | |' >> "$SCRATCH/doc.md"
  expect "class name $class, child rows are still checked" "MM05 MM11 MM21" --skip-status-check
done
table 1 2
printf '{"I1": {"state": "OPEN"}, "I2": {"state": "CLOSED"}}\n' > "$SCRATCH/state.json"
doc 'graph LR' '    I1["one"]' '    I2["two"]' '    class I1 a/b' '    class I2 ready'
expect "class name a/b, a fault in another node is reported too" "MM05 MM11 MM15" --github-state "$SCRATCH/state.json"
table 1

# also <diagram line>... : adds another diagram to the document
also() {
  {
    printf '%s\n' '' '```mermaid'
    printf '%s\n' "$@"
    printf '%s\n' '```'
  } >> "$SCRATCH/doc.md"
}
first() { doc 'graph LR' '    I1["one"]' '    I1 --> M2["two"]' '    class I1,M2 done'; }

# An arrow in the quoted label of a node that stands alone on its line is no edge. On every other
# line it counts, and so it does in a diagram where the script can't be sure of the quotes.
echo "Arrows in labels"
HINT="an arrow in a label is no edge, one beside it is (#2918):"

# in_both <name> <rules in a subgraph> <rules after a class line> <diagram line>...
in_both() {
  local name="$1" inside="$2" after="$3"; shift 3
  doc 'graph LR' '    subgraph Group["g"]' "$@" '    end' '    class I1,M2 done'
  expect "$name, in a subgraph" "$inside" --skip-status-check
  doc 'graph LR' '    class I1,M2 done' "$@"
  expect "$name, after a class line" "$after" --skip-status-check
}
in_both "an arrow in a label" clean clean '    I1["old --> new"]' '    M2["a --- b"]'
in_both "an arrow in a label with other brackets in it" clean clean '    I1["f() --> {g}"]'
in_both "an arrow in a label, every other quoted line a node or a subgraph" clean clean \
  '    I1["old --> new"]' '    subgraph Inner["i"]' '    M2("c")' '    end' '    %% a note' '    M3{"c --> d"}  ' '    class M3 done'
in_both "an arrow in a round and a curly label" clean clean '    I1("old --> new")' '    M2{"a --> b"}'

in_both "a plain edge" MM03 MM04 '    I1 --> M2'
in_both "a plain edge beside an arrow in a label" MM03 MM04 '    I1["old --> new"]' '    I1 --> M2'
in_both "an edge from a node with an arrow in its label" MM03 MM04 '    I1["old --> new"] --> M2'
in_both "an edge between two labels, an arrow in the first" MM03 MM04 '    I1["a --> b"] --> M2["c"]'
in_both "an edge between two labels, an arrow in both" MM03 MM04 '    I1["a --> b"] --- M2["c --> d"]'
in_both "an edge with a quoted label" MM03 MM04 '    I1 -- "text" --> M2'
in_both "an edge with an arrow in its label in pipes" MM03 MM04 '    I1 -->|"a --> b"| M2'
in_both "an edge after a label that isn't closed" MM03 MM04 '    I1["one] --> M2'
in_both "an edge between a label that isn't closed and one that is" MM03 MM04 '    I1["one] --> M2["two"]'
in_both "an edge between a label that is closed and one that isn't" MM03 MM04 '    I1["one"] --> M2["two]'
in_both "an edge between two labels with one quote mark each" MM03 MM04 '    I1["one] --> M2[two"]'
in_both "the same with round brackets" MM03 MM04 '    I1("one) --> M2(two")'
in_both "the same with curly brackets" MM03 MM04 '    I1{"one} --> M2{two"}'
in_both "an edge between two labels with one bracket each in their text" MM03 MM04 '    I1{"x("} --> M2{")y"}'
in_both "an edge between labels with their own kind of bracket and another" MM03 MM04 '    I1["[x] ("] --> M2[") y"]'
in_both "an edge between round labels with a square bracket each" MM03 MM04 '    I1("f()[") --> M2("]g")'
in_both "an edge from a flag with a bracket in its label" MM03 MM04 '    I1>"a {"] --> M2["} b"]'
in_both "an edge with a bracket in its own label" MM03 MM04 '    I1 -- "x(" --> M2{")y"}'
in_both "an edge after a label over two lines" MM03 MM04 '    I1["one' '    two ("] --> M2[") y"]'
in_both "the same, with a second label that runs on" MM03 MM04 '    I1["one' '    two ("] --> M2[") y' '    z"]'
in_both "an edge after a quote mark without a pair" MM03 MM04 '    I1[6" pipe]; I1["x ("] --> M2[") y"]'
in_both "an edge between two labels with a quote mark in their text" MM03 MM04 '    I1[a("b] --> M2[c")d]'
in_both "an edge between two flags with a quote mark in their text" MM03 MM04 '    I1>a ("] --> M2[") b]'
in_both "an edge between two slanted labels with a quote mark in their text" MM03 MM04 '    I1[/x ("/] --> M2[/") y/]'
in_both "an edge from a label in the @ form" MM03 MM04 '    I1@{ label: "a } b (" } --> M2[") y"]'
in_both "an edge from a label with a border" MM03 MM04 '    I1[|borders:lt|"a ] b ("] --> M2[") y"]'
in_both "an edge after another with a bracket in its text" MM03 MM04 '    I1 -- a [b --> I1["c ] ("]; I1 --> M2[") d"]'
# In these the line with the arrow looks like one node with a label, but the quote mark before the
# arrow ends a text and the one after it starts the next. Mermaid draws the edge.
in_both "an edge between the texts of two other edges" "MM03 MM03" MM04 '    I1 -- "one' '    M2(" --> I1 -- ")' '    two" --> M2'
in_both "the same, with a quote mark in a name" "MM03 MM03" MM04 '    x"; I1 -- "one' '    M2(" --> I1 -- ")' '    two" --> y"'
in_both "an edge between two links" MM03 MM04 '    click I1 call f(' '    I1["); I1 --> M2; click I1 call g("]' '    )'
in_both "an edge between two descriptions" MM03 MM04 '    accDescr {' '    I1["a } I1 --> M2; accDescr { z"]' '    }'

# Stricter than Mermaid: the script isn't sure of the quotes, so an arrow in a label counts
in_both "an arrow in a label, two nodes on the line" MM03 MM04 '    I1["old --> new"]; M2["c"]'
in_both "an arrow in a label, a comment with quotes" MM03 MM04 '    %% see "x"' '    I1["old --> new"]'
in_both "an arrow in a subgraph's title" MM03 "MM03 MM04" '    subgraph Inner["a --> b"]' '    end'
in_both "an arrow in a label, a percent sign in another" MM03 MM04 '    I1["old --> new"]' '    M2["90%"]'
in_both "an arrow in a label with its own kind of bracket in it" MM03 MM04 '    I1("f() --> g")'
in_both "an arrow in a label without quotes" MM03 MM04 '    I1[old --> new]'

# The blockers of a node are read from the edges too
HINT="a label blocks no node, an edge does (#2918):"
table 1 2 3
printf '{"I1": {"state": "OPEN"}, "I2": {"state": "OPEN"}, "I3": {"state": "OPEN"}}\n' > "$SCRATCH/state.json"
# blocked_and_ready <name> <rules if I2 is blocked> <rules if I2 is ready> <diagram line>...
blocked_and_ready() {
  local name="$1" blocked="$2" ready="$3"; shift 3
  doc 'graph LR' "$@" '    class I1,I3 ready' '    class I2 blocked'
  expect "$name, a blocked node" "$blocked" --github-state "$SCRATCH/state.json"
  doc 'graph LR' "$@" '    class I1,I3 ready' '    class I2 ready'
  expect "$name, a ready node" "$ready" --github-state "$SCRATCH/state.json"
}
NODES=('    subgraph Group["g"]' '    I1["rename I3 --> I2"]' '    I2["two"]' '    I3["three"]' '    end')
blocked_and_ready "an arrow between two issues in a label" MM17 clean "${NODES[@]}"
blocked_and_ready "the same with an edge" clean MM18 "${NODES[@]}" '    I3 --> I2'
blocked_and_ready "an edge between the texts of two other edges" clean MM18 '    I1 -- "one' '    I1(" --- I3 --> I2 -- ")' '    two" --> I2'
blocked_and_ready "an edge after a label over two lines" clean MM18 '    I3["one' '    two ("]; I1 --> I2[") y"]'
blocked_and_ready "an edge after a quote mark without a pair" clean MM18 '    I3[6" pipe]; I3["x ("]; I1 --> I2[") y"]'
table 1

echo "Blanks after a class name"
printf '{"I1": {"state": "CLOSED"}}\n' > "$SCRATCH/state.json"
HINT="the end of a class line is no part of the node's name (#2918):"
doc 'graph LR' '    I1["one"]' '    M2["two"]' '    class I1 done ' $'    class M2 done \t'
expect "a class name with blanks after it" clean --skip-status-check
doc 'graph LR' '    I1["one"]' '    M2["two"]' '    class I1 done '
expect "a node without a class beside it" "MM11" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 finished '
expect "an unknown class with a blank after it" "MM05" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 done' '    class '
expect "a class line with no node and no class" "MM05" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 ready '
expect "a class with a blank after it is checked against the GitHub state" "MM15" --github-state "$SCRATCH/state.json"
doc 'graph LR' '    I1["one"]' '    class I1 tracksDesign '
printf '%s\n' '| [#1: one](u/1) | None |' >> "$SCRATCH/doc.md"
expect "a class with a blank after it is checked against the child rows" "MM21" --skip-status-check

# Every rule that reads nodes, their classes or the state of an issue, each with a document it
# must refuse. The arrow in I1's label and the blanks after the classes must not hide the fault.
echo "Faults beside a blank and an arrow in a label"
HINT="a blank after a class or an arrow in a label hides the fault (#2918):"
table 1 2 3
# hidden <rules> <class of I2> <state of I2> <label of I2 on GitHub, or ""> [diagram line]...
hidden() {
  local rules="$1" class="$2" state="$3" label="$4"; shift 4
  jq -n --arg state "$state" --arg label "$label" '{I1: {state: "OPEN"}, I3: {state: "OPEN"},
    I2: {state: $state, labels: [$label | select(. != "")]}}' > "$SCRATCH/state.json" || unwritten
  doc 'graph LR' '    I1["rename I3 --> I2"]' '    I2["two"]' '    I3["three"]' "$@" \
    '    class I1,I3 ready ' "    class I2 $class "
  expect "$rules, I2 is $class and $state${label:+, labelled $label}" "$rules" --github-state "$SCRATCH/state.json"
}
hidden MM09 ready OPEN "" '    I4["four"]' '    class I4 ready '
hidden MM10 ready OPEN "" '    Other["x"]'
hidden MM11 ready OPEN "" '    M4["four"]'
hidden MM15 ready CLOSED ""
hidden MM15 "done" OPEN ""
while read -r label class no_class no_label; do
  hidden "$no_class MM17" blocked OPEN "$label"
  child=""; if [[ "$class" == tracks* ]]; then child=" MM21"; fi
  hidden "$no_label$child" "$class" OPEN ""
done <<< "$LABELS"
hidden MM17 blocked OPEN ""
hidden MM18 ready OPEN "" '    I3 --> I2'
hidden MM19 needsDesign OPEN needs-design '    I3 --> I2'
table 1 2 3 4
hidden MM06 ready OPEN ""
table 1
printf '%s\n' '---' 'status: Current' '---' > "$SCRATCH/DESIGN-c.md"
doc 'graph LR' '    I1["old --> new"]' '    class I1 tracksDesign '
printf '%s\n' '| [#1: one](u/1) | None |' '| ^_Child: [DESIGN-c.md](DESIGN-c.md)_ | |' >> "$SCRATCH/doc.md"
expect "MM20, a finished child design" "MM20" --skip-status-check

# text <line>... : writes a Planned document with these lines and nothing else
text() { printf '%s\n' '---' 'status: Planned' '---' '' "$@" > "$SCRATCH/doc.md"; }
OTHER=('```mermaid' 'graph LR' '    A --> B' '```' '')
ISSUES=('## Implementation Issues' '' '```mermaid' 'graph LR' '    I1["one"]' '    class I1 done' '```' '')
LEGEND=('**Legend**: Green = done' '')

# \b is a word edge in grep, but a backspace in GNU awk and mawk. The count of diagrams is
# therefore tried with each of the two that is installed.
echo "More than one diagram"
HINT="the count of issue diagrams is wrong (#2912):"
awks=0
for awk in gawk mawk; do
  awk_path=$(command -v "$awk") || { echo "  [SKIP] $awk is not installed"; continue; }
  awks=$((awks + 1))
  ln -sf "$awk_path" "$SCRATCH/bin/awk"

  first; also 'graph LR' '    I3["three"]' '    class I3 done'
  expect "two issue dependency diagrams, the second with an issue ($awk)" "MM08" --skip-status-check
  first; also 'graph LR' '    M4["four"]' '    class M4 done'
  expect "two issue dependency diagrams, the second with a milestone ($awk)" "MM08" --skip-status-check
  first; also 'graph LR' '    subgraph M5["m"]' '    I3["three"]' '    end'
  expect "two issue dependency diagrams, the second in a subgraph ($awk)" "MM08" --skip-status-check
  first; also 'graph LR' '    A["a"] --> B[("b")]' '    B --> AI1["c"]' '    AM4["d"] --> I1x["e"]'
  expect "an issue diagram beside another kind ($awk)" clean --skip-status-check
  first; also 'graph LR' '    subgraph M5["m"]' '    A["a"]' '    end' '    subgraph I6 ["i"]' '    B["b"]' '    end' '    M5 --> I6'
  expect "a subgraph's name doesn't make an issue diagram ($awk)" clean --skip-status-check

  HINT="the legend is the one after the issue diagram (#2918):"
  text '## Context' '' "${OTHER[@]}" "${ISSUES[@]}" "${LEGEND[@]}"
  expect "a legend, another kind of diagram in a section before ($awk)" clean --skip-status-check
  text '## Context' '' "${OTHER[@]}" "${OTHER[@]}" "${ISSUES[@]}" "${LEGEND[@]}"
  expect "a legend, two other diagrams before ($awk)" clean --skip-status-check
  text "${ISSUES[@]}" '## Next'
  expect "no legend ($awk)" "MM14" --skip-status-check
  text "${ISSUES[@]}" '## Next' '' "${LEGEND[@]}"
  expect "a legend in the next section only ($awk)" "MM14" --skip-status-check
  text '## Context' '' "${OTHER[@]}" "${ISSUES[@]}" '## Next'
  expect "no legend, another kind of diagram in a section before ($awk)" "MM14" --skip-status-check
  text '## Context' '' "${OTHER[@]}" "${LEGEND[@]}" "${ISSUES[@]}"
  expect "only the diagram in a section before has a legend ($awk)" "MM14" --skip-status-check
  text "${ISSUES[@]:0:2}" "${OTHER[@]}" "${LEGEND[@]}" "${ISSUES[@]:2}"
  expect "only the diagram before it in the same section has a legend ($awk)" "MM14" --skip-status-check
  text "${ISSUES[@]}" "${OTHER[@]}" "${LEGEND[@]}"
  expect "a legend below another diagram in the same section ($awk)" clean --skip-status-check
  HINT="the count of issue diagrams is wrong (#2912):"
done
rm -f "$SCRATCH/bin/awk"
if [ "$awks" -eq 0 ]; then report FAIL "the count of diagrams was tried" "neither gawk nor mawk is installed"; fi

echo "mermaid self-test: $pass passed, $fail failed."
[ "$fail" -eq 0 ]
