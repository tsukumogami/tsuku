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
doc 'graph LR' '    I2["two"]' '    I3["three"]' '    Other["x"]' '    class I3 done'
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
doc 'graph LR' '    I1["one"]' "    I2$ZEROS" "    I3$ZEROS" "    I4$ZEROS" "    class I1,I2$ZEROS,I3$ZEROS,I4$ZEROS done"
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

# The check reads lines and doesn't parse Mermaid, so an arrow in a label counts as an edge. MM03.md
# and MM04.md tell the author to write it another way.
echo "Arrows in labels"
HINT="a label is read like the rest of its line (#2918):"
for arrow in '→:clean:clean' 'to:clean:clean' '-->:MM03:MM04' '---:MM03:MM04'; do
  IFS=: read -r arrow inside after <<< "$arrow"
  doc 'graph LR' '    subgraph Group["g"]' "    I1[\"old $arrow new\"]" '    end' '    class I1 done'
  expect "$arrow in a label, in a subgraph" "$inside" --skip-status-check
  doc 'graph LR' '    class I1 done' "    I1[\"old $arrow new\"]"
  expect "$arrow in a label, after a class line" "$after" --skip-status-check
done
doc 'graph LR' '    subgraph Group["old --> new"]' '    I1["one"]' '    end' '    class I1 done'
expect "--> in a subgraph's title" "MM03" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 done' '    subgraph Group["old --> new"]' '    end'
expect "--> in a subgraph's title, after a class line" "MM03 MM04" --skip-status-check
table 1 2 3
printf '{"I1": {"state": "OPEN"}, "I2": {"state": "OPEN"}, "I3": {"state": "OPEN"}}\n' > "$SCRATCH/state.json"
doc 'graph LR' '    I1["rename I3 --> I2"]' '    I2["two"]' '    I3["three"]' '    class I1,I2,I3 ready'
expect "I3 --> I2 in the label of I1 makes I1 a blocker of I2" "MM18" --github-state "$SCRATCH/state.json"
table 1

echo "Blanks after a class name"
printf '{"I1": {"state": "CLOSED"}}\n' > "$SCRATCH/state.json"
HINT="the end of a class line is no part of the node's name (#2918):"
doc 'graph LR' '    I1["one"]' '    M2["two"]' '    class I1 done ' $'    class M2 done \t'
expect "a class name with blanks after it" clean --skip-status-check
doc 'graph LR' '    I1["one"]' '    M2["two"]' '    class I1 done '
expect "a node without a class, beside a class line with a blank after it" "MM11" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 finished '
expect "an unknown class with a blank after it" "MM05" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 done' '    class '
expect "a class line with no node and no class" "MM05" --skip-status-check
doc 'graph LR' '    I1["one"]' $'    class I1 done\r'
expect "a class name with a carriage return after it" "MM05 MM11" --skip-status-check
doc 'graph LR' '    I1["one"]' '    class I1 ready '
expect "a class with a blank after it is checked against the GitHub state" "MM15" --github-state "$SCRATCH/state.json"
doc 'graph LR' '    I1["one"]' '    class I1 tracksDesign '
printf '%s\n' '| [#1: one](u/1) | None |' >> "$SCRATCH/doc.md"
expect "a class with a blank after it is checked against the child rows" "MM21" --skip-status-check

# Rules that read the nodes, their classes or the state of an issue, from MM06 to MM21, each with a
# document it must refuse. The blanks after the classes must not hide the fault. Left out: MM07 and
# MM08, which stop before the blanks are cut, and MM21 for a child row on a node of another class.
echo "Faults beside a blank after a class name"
HINT="a blank after a class hides the fault (#2918):"
table 1 2 3
# hidden <rules> <the fault> <class of I2> <state of I2> <label of I2 on GitHub, or ""> [diagram line]...
hidden() {
  local rules="$1" fault="$2" class="$3" state="$4" label="$5"; shift 5
  jq -n --arg state "$state" --arg label "$label" '{I1: {state: "OPEN"}, I3: {state: "OPEN"},
    I2: {state: $state, labels: [$label | select(. != "")]}}' > "$SCRATCH/state.json" || unwritten
  doc 'graph LR' '    I1["one"]' '    I2["two"]' '    I3["three"]' "$@" \
    '    class I1,I3 ready ' "    class I2 $class "
  expect "$rules, $fault" "$rules" --github-state "$SCRATCH/state.json"
}
hidden MM09 "I4 is not in the table" ready OPEN "" '    I4["four"]' '    class I4 ready '
hidden MM10 "a node is named Other" ready OPEN "" '    Other["x"]'
hidden MM11 "M4 has no class" ready OPEN "" '    M4["four"]'
hidden MM15 "I2 is ready, but closed" ready CLOSED ""
hidden MM15 "I2 is done, but open" "done" OPEN ""
while read -r label class no_class no_label; do
  hidden "$no_class MM17" "I2 is blocked by nothing and labelled $label" blocked OPEN "$label"
  child=""; if [[ "$class" == tracks* ]]; then child=" MM21"; fi
  hidden "$no_label$child" "I2 is $class without the label $label" "$class" OPEN ""
done <<< "$LABELS"
hidden MM17 "I2 is blocked by nothing" blocked OPEN ""
hidden MM18 "I2 is ready, but I3 blocks it" ready OPEN "" '    I3 --> I2'
hidden MM19 "I2 needs a design, but I3 blocks it" needsDesign OPEN needs-design '    I3 --> I2'
table 1 2 3 4
hidden MM06 "I4 is not in the diagram" ready OPEN ""
table 1
printf '%s\n' '---' 'status: Current' '---' > "$SCRATCH/DESIGN-c.md"
doc 'graph LR' '    I1["one"]' '    class I1 tracksDesign '
printf '%s\n' '| [#1: one](u/1) | None |' '| ^_Child: [DESIGN-c.md](DESIGN-c.md)_ | |' >> "$SCRATCH/doc.md"
expect "MM20, a finished child design" "MM20" --skip-status-check

# nodes <name> <diagram line>... : I1, I2 and I3 are nodes of these lines, and the only issue nodes. The
# first run shows by MM06 that none is missed, and by MM09 and MM11 that there are no others; the
# second that all three are reported when the table lacks them. A milestone node needs a class line of
# its own, or MM11 reports it.
nodes() {
  local name="$1"; shift
  table 1 2 3
  doc 'graph LR' "$@" '    class I1,I2,I3 ready'
  expect "nodes, $name ($awk)" clean --skip-status-check
  table 9
  expect "nodes, $name, none in the table ($awk)" "MM06 MM09 MM09 MM09" --skip-status-check
}

# A name is a node only where one may stand: at the start of a line, or after ";", "&", "|", "}", a
# link, "end" or "style". They run with each awk, so they are a function that the loop below calls.
node_cases() {
  HINT="a name is taken for a node, or a node isn't seen (#2924):"
  table 1 2
  doc 'graph LR' '    I1["one"]' '    class I1 ready'
  expect "issue 2 is nowhere in the diagram ($awk)" "MM06" --skip-status-check
  doc 'graph LR' '    I1["see I2"]' '    class I1,I2 ready'
  expect 'issue 2 is only in the label I1["see I2"] and a class line'" ($awk)" "MM06" --skip-status-check
  doc 'graph LR' '    I1["one"]' '    class I1,I2 ready'
  expect "issue 2 is only in a class line ($awk)" "MM06" --skip-status-check
  doc 'graph LR' '    I1["one"]' '    %% I1 --> I2' '    class I1 ready'
  expect "issue 2 is only in a comment ($awk)" "MM06" --skip-status-check
  doc 'graph LR' '    subgraph I2["two"]' '    I1["one"]' '    end' '    I1 --> I2' '    class I1 ready'
  expect "issue 2 is only a subgraph's name ($awk)" "MM06" --skip-status-check
  table 1
  for label in 'see I9' 'I9' '(I9)' '5 - I9' 'a -- I9' 'see I9", or I9' $'see\tI9 \001 I9'; do
    doc 'graph LR' "    I1[\"$label\"]" '    class I1 ready'
    expect "I9 is only in the label ${label//[$'\t\001']/?} ($awk)" clean --skip-status-check
  done
  doc 'graph LR' '    I1["see I9"] --> M2["and I8"]' '    class I1,M2 ready'
  expect "names in two labels on one line ($awk)" clean --skip-status-check
  doc 'graph LR' '    I1 -->|see I9| M2' '    I1 -- see I8 --> M2' '    class I1,M2 ready'
  expect "a name in the text of an edge ($awk)" clean --skip-status-check

  nodes "a chain, spaces around the arrows" '    I1 --> I2 --> I3'
  nodes "a chain, no spaces" '    I1-->I2-->I3'
  nodes "a chain with labels" '    I1["a"] --> I2("b") --> I3{"c"}'
  nodes "a chain with labels, no spaces" '    I1["a"]-->I2("b")-->I3{"c"}'
  nodes "edge text in pipes" '    I1 -->|"a"| I2 -->|b| I3'
  nodes "edge text in pipes, no spaces" '    I1-->|"a"|I2-->|b|I3'
  nodes "edge text in quotes" '    I1 -- "a" --> I2 -- "b" --> I3'
  nodes "edge text in quotes, no spaces" '    I1--"a"-->I2--"b"-->I3'
  nodes "joined with &, in front" '    I1 & I2 --> I3'
  nodes "joined with &, behind, no spaces" '    I1-->I2&I3'
  nodes "one line, with semicolons" '    I1-->I2;I3;'
  for link in '---' '---->' '--x' '--o' 'x--x' '<-->' '==>' '===' '-.->' '-.-' '~~~'; do
    nodes "$link" "    I1 $link I2" "    I2$link""I3"
  done
  nodes "in a subgraph" '    subgraph M5["m"]' '    I1' '    I2["b"]' '    end' '    I1 & I2 --> I3'
  nodes "an edge from a subgraph without a title" '    subgraph M5' '    I1' '    end' '    subgraph M6;' '    I2' '    end' \
    '    M5 --> I3' '    M6 --> I3'
  nodes "joined with &, on both sides" '    I1 & I2 --> I3 & M4' '    class M4 ready'
  nodes "after the end of a subgraph" '    subgraph Group' '    I1' '    end I2' '    I3'
  nodes "a style line after the end of two subgraphs" '    subgraph Group' '    subgraph Part' '    I1' \
    '    end end style I2 stroke:#e0e0e0' '    I3'
  nodes "after an accDescr" '    accDescr { about I9 } I1' '    accDescr {' '    about I9 } I2' '    I3'
  nodes "edge text without quotes" '    I1 -- a --> I2 == b ==> I3' '    I2 -. c .-> I3'
  nodes "a shape in braces" '    I1@{ shape: rect, label: "see I9" } --> I2@{ shape: rect }' '    I3@{ shape: rect }'
  nodes "tabs" $'\tI1\t-->\tI2' $'\tI2\t-->|a|\tI3'
  nodes "a comment at the end of a line" '    I1 --> I2 %% see I9' '    I2 --> I3 %% see I8'
  nodes "several statements on one line" '    I1-->I2; I2-->I3;'
  nodes "a class on the node" '    I1:::ready --> I2:::ready' '    I3:::ready'
  nodes "a style line" '    I1 --> I2' '    style I3 stroke:#e0e0e0'
  nodes "an unclosed directive" '    %%{init: x' '    I1 --> I2 --> I3'
  nodes "a directive on the same line" '    %%{init: {}}%% I1 --> I2 --> I3'
  nodes "a carriage return as the end of a line" $'    I1 --> I2\r    I3'
  nodes "a no-break space" $'    I1 -->\xc2\xa0I2' $'\xc2\xa0I3'
  nodes "one quote mark in a label" '    I1[5" tall] --> I2[6" tall]' '    I3["x"]'
  nodes "a title with the node's name in it" '    subgraph I1 and more' '    I2' '    end' '    I2 --> I3' '    I2 --> I1'

  table 1 2 3
  doc 'graph LR' '    I1 & I2 --> I3 & M4' '    class I1,I2,I3 ready'
  expect "M4 has no class, joined with & at the end ($awk)" "MM11" --skip-status-check
  table 1 2
  printf '{"I1": {"state": "OPEN"}, "I2": {"state": "OPEN"}}\n' > "$SCRATCH/state.json"
  doc 'graph LR' '    I1 --> I2["see I9"]' '    class I1,I2 ready'
  expect "I1 blocks I2, though I2's label names another issue ($awk)" "MM18" --github-state "$SCRATCH/state.json"
  table 1
}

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

  first; also 'graph LR' '    M4 --> M5' '    class M4,M5 done'
  expect "two issue dependency diagrams, the second with milestones in an edge only ($awk)" "MM08" --skip-status-check
  first; also 'graph LR' '    A["see I3"] -->|see I4| B["and M5"]' '    %% I6'
  expect "names in the labels of another kind of diagram ($awk)" clean --skip-status-check
  text '## Context' '' '```mermaid' 'sequenceDiagram' '    A->>B: phase M1 starts' '```' '' "${ISSUES[@]}" "${LEGEND[@]}"
  expect "phase M1 starts, in a sequence diagram in a section before ($awk)" clean --skip-status-check

  HINT="a diagram of another kind is taken for an issue diagram, or an issue diagram is skipped (#2924):"
  first; also gantt '    M1 :milestone, m1, 2024-01-01, 0d'
  expect "a milestone in a gantt chart ($awk)" clean --skip-status-check
  first; also '' '---' 'title: M1' '---' '%%{init: {}}%%' '%% M1' $'  sequenceDiagram\r' '    M1->>A: hi'
  expect "a sequence diagram with a participant M1, lines before its name ($awk)" clean --skip-status-check
  first; also 'stateDiagram-v2' '    [*] --> M1' "    %% $FILLER"
  expect "a long state diagram with a state M1 ($awk)" clean --skip-status-check
  table 1 2
  text '```mermaid' gantt '    I2 :milestone, m1, 2024-01-01, 0d' '```' '' "${ISSUES[@]}" "${LEGEND[@]}"
  expect "issue 2 is only in a gantt chart in front ($awk)" "MM06" --skip-status-check
  table 1
  first; also 'gantt --> M2' '    class M2 done'
  expect "a graph without its first line, with a node named gantt ($awk)" "MM08" --skip-status-check

  node_cases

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
