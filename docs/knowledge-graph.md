# Knowledge Graph

AxiomEngine models curriculum prerequisites using an in-memory directed graph. The graph governs local context extraction during adaptive plan generation, topological prerequisite ordering, and student cognitive state classification.

To write a curriculum, start with [the file format](#graph_file-format-and-validation). The sections before it describe the program.

## Tuple Model

The knowledge graph models domain relationships as directed Subject-Relation-Object (SRO) triples represented by `domain.GraphTuple`:

```json
{
  "subject": "Polymorphism",
  "relation": "depends_on",
  "object": "Inheritance"
}
```

A directed edge originates at `subject` and terminates at `object`, labeled by `relation`.

### In-Memory Representation

The graph is loaded into `graph.InMemoryGraph` (`internal/graph/memory.go`), which has seven indexes:
- `forward: map[string][]domain.GraphTuple`: Outgoing edges indexed by `subject`.
- `reverse: map[string][]domain.GraphTuple`: Incoming edges indexed by `object`.
- `nodes: map[string]bool`: Complete set of all unique concept names.
- `canonical: map[string]string`: Canonical representation (`internal/graph/canonical.go`) mapped to authoritative stored node name.
- `all: []domain.GraphTuple`: Slice containing every unique tuple.
- `links: map[string][]domain.Resource`: [Approved links](#approved-links) indexed by stored node name.
- `explanations: map[string]string`: [Approved explanations](#approved-explanations) indexed by stored node name.

Each `InMemoryGraph` is immutable. Read operations (BFS subgraph extraction, iterative DFS prerequisite traversal, and existence checks) run concurrently without mutex contention. With reload enabled, publication replaces the graph and its SHA-256 revision together. Each invocation pins one revision before topic validation and uses it through prompt preparation and final output, including queued and streaming plans. [Curriculum rollout](operations.md#curriculum-rollout)

## Relations and Semantics

The graph supports two edge relations:

| Relation | Semantic Meaning | Prerequisite Behavior |
|---|---|---|
| `depends_on` | Strict conceptual prerequisite. The `subject` cannot be understood without prior knowledge of the `object`. | Traversed by `GetPrerequisiteChain` as an upstream dependency. |
| `is_a` | Taxonomic specialization. The `subject` is a specific subtype or implementation of the `object`. | Traversed by `GetPrerequisiteChain` identically to `depends_on`, ensuring foundational abstractions precede specializations. |

## Node Naming

Concept node names in the knowledge graph are indexed canonically to support matching across casing, spacing, and Unicode representation differences.

After outer whitespace is trimmed, subject and object node names must be non-empty and at most 128 Unicode runes. Node names cannot contain commas, Unicode control characters (`unicode.Cc`), format characters (`unicode.Cf`), the separators U+2028 and U+2029, other characters that nobody can see, such as U+3164, or the Unicode replacement character U+FFFD. Variation selectors are allowed after the characters that have variants in Unicode, such as emoji, symbols, digits, Chinese characters and full-width punctuation, but only one at a time. The two joiners U+200C and U+200D are allowed between letters or marks, as Persian and Indic scripts need them, and U+200D also at the end of a word after a mark. Commas cannot be addressed as a single name because the cognitive-graph `topics` query parameter splits values on commas. Printable Unicode such as `Recursión` and `Straße` remains supported. Invalid UTF-8 sequences are rejected because `encoding/json` replaces invalid bytes with U+FFFD. Canonical request matching remains unchanged.

Canonical normalization (`internal/graph/canonical.go`) applies:
1. Removal of Unicode format characters (`unicode.Cf`).
2. Whitespace collapsing and trimming via `strings.Fields`.
3. Unicode case folding via `cases.Fold()`.
4. Unicode Normalization Form C (`norm.NFC`).

If no topic has this form, a second one decides: it also ignores character width and other compatibility forms (`norm.NFKC`) and reads the decimal digits of every script as 0 to 9. `圆(第24章)` finds `圆（第２４章）`, and `الدرس 12` finds `الدرس ١٢`. A raised or lowered digit counts as a plain one (`m2` finds `m²`), except beside a number: `102` does not find `10²`. A typed name of more than 128 characters has no second form. The second form counts only if it fits exactly one topic; a reply of the model means the topic that the request asked for. The topic search uses it in the same way, but returns every match. Answers have the name as the curriculum writes it.

Distinct stored node names cannot share the same canonical form. During graph loading, the loader rejects any collision where two distinct node names produce an identical canonical key with `tuple %d at line %d has canonical node name collision: %q and %q`. If both names in the message look the same, one has an invisible difference, such as a separate accent mark. Copy one name over the other.

Original spellings, casing, and spacing of stored graph nodes are preserved in memory and returned in API responses. Accents count, and so does hamza: `Reyes Catolicos` does not find `Reyes Católicos`, and `الاعراب` does not find `الإعراب`.

### Language

Write the topic names in the language of your learners. The keys and relations of the file stay in English.

For a study plan, the service asks the model to write explanations and resource titles in the language of the topic names. A model can still answer in English, above all a small one. An [approved explanation](#approved-explanations) always keeps your text.

If a topic name has two meanings, such as `Networks` in biology, a link of the model can belong to the other subject. `RESOURCE_LINK_APPROVED_ONLY=true` keeps links of the model out of the plans.

## Querying Topics and Prerequisite Paths

`InMemoryGraph` provides methods for inspecting topics, direct neighbor relationships, and topological study paths:

- `Topics(filter string) []domain.Topic`: Returns all curriculum concepts sorted alphabetically by stored name. When `filter` is non-empty, matches topics whose canonical name contains the canonical filter string (`strings.Contains(Canonical(name), Canonical(filter))`). Each `domain.Topic` entry contains the stored `Name`, direct `Prerequisites`, and direct `Dependents`. If no concepts match, returns an empty slice.
- `Prerequisites(topic string) []string`: Returns a sorted, deduplicated slice of direct prerequisites for a concept, following outgoing edges from `forward` across both `depends_on` and `is_a` relations.
- `Dependents(topic string) []string`: Returns a sorted, deduplicated slice of direct dependents for a concept, following incoming edges from `reverse` across both `depends_on` and `is_a` relations.
- `Path(topic string) (domain.TopicPathResponse, bool)`: Resolves `topic` against canonical node names. If found, returns a `domain.TopicPathResponse` with `Topic` set to the stored name, `PrerequisiteChain` containing all transitive prerequisites in topological study order (excluding the requested concept itself), and `Dependents` containing direct dependents. Returns `false` if the concept is not found in the graph.

All querying methods return newly allocated defensive copies of topic and relationship slices, ensuring concurrent callers cannot mutate internal graph indices.

## Seed Graph Summary

When `GRAPH_FILE` is unset, AxiomEngine loads an embedded seed graph containing 20 triples across 23 computer science concepts defined in [internal/graph/seed.json](../internal/graph/seed.json).

The embedded seed curriculum structural summary:
- **Concepts**: 23 unique concept nodes.
- **Relations**: 20 total relations (17 `depends_on`, 3 `is_a`).
- **Roots**: `Arrays`, `Functions`, `Pointers`, `Variables`.
- **Longest Chain**: 6 concepts in topological study order: `Variables` → `Objects` → `Classes` → `Abstract Classes` → `Interfaces` → `Design Patterns`.

### Seed Graph Topology

In the visual legend, solid arrows mean “required before” and point from a prerequisite to the topic that needs it. Dashed arrows mean “has subtype” and point from a general topic to its subtype. Both relations are drawn in study order, pointing from the foundational concept to the dependent concept.

The drawing maps to the stored curriculum triples `(subject, relation, object)` where `subject` depends on or is a subtype of `object`: a stored `(A, depends_on, B)` tuple means B is required before A (drawn B → A), while a stored `(A, is_a, B)` tuple means B has subtype A (drawn B --▸ A).

The diagram groups the topics by connected component: Object-oriented, Graphs and trees, Algorithms, and Arrays and hashing, which holds Binary Search with Arrays and Hash Tables, its only prerequisite. Within a group, topics read left to right and downward in prerequisite order, and no arrow crosses a group border. Motion follows Variables → Objects → Classes → Abstract Classes → Interfaces → Design Patterns, then Pointers → Linked Lists → Trees → Binary Search Trees → AVL Trees, and pauses before repeating; with reduced motion the image is static.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/diagrams/seed-graph-dark.svg">
  <img src="assets/diagrams/seed-graph-light.svg" alt="Seed knowledge graph with 23 topics and 20 relations, grouped by connected component: Object-oriented, Graphs and trees, Algorithms, and Arrays and hashing. Circles advance right or down by prerequisite depth. Solid arrows mean required before; dashed arrows mean has subtype. Motion follows Variables to Objects to Classes to Abstract Classes to Interfaces to Design Patterns, then Pointers to Linked Lists to Trees to Binary Search Trees to AVL Trees.">
</picture>

## GRAPH_FILE Format and Validation

Custom curricula can be loaded by setting the `GRAPH_FILE` environment variable to the path of a JSON file.

### Format Example

```json
[
  {
    "subject": "Merge Sort",
    "relation": "depends_on",
    "object": "Recursion"
  },
  {
    "subject": "Recursion",
    "relation": "depends_on",
    "object": "Functions"
  },
  {
    "subject": "Binary Search Trees",
    "relation": "is_a",
    "object": "Trees"
  }
]
```

### Approved Links

An object with `topic` and `resources` lists the links that you approve for a topic. It stands in the same array as the tuples, so this is a complete file:

```json
[
  {
    "subject": "Recursion",
    "relation": "depends_on",
    "object": "Functions"
  },
  {
    "topic": "Recursion",
    "resources": [
      {
        "title": "Recursion, step by step",
        "url": "https://example.com/recursion",
        "resource_type": "video"
      },
      {
        "title": "Recursion exercises",
        "url": "https://example.com/recursion/exercises",
        "resource_type": "exercise"
      }
    ]
  }
]
```

A study plan then has only these links as `resources` of the topic, never one of the model: those that fit the learning style of the request, or the first three if none does or the request has no style. The item says so with `"resources_source": "approved"`; links of the model have `model`. The [study order](api.md#post-apiv1topicsorder) and the [next topics](api.md#post-apiv1topicsnext) return at most three of them for each topic, over HTTP and MCP, so they also reach callers without a model.

- **Topic**: It must occur in a tuple, and each topic has at most one such object. The object can stand anywhere in the array. Capital letters and repeated spaces do not count, as in [requests](#node-naming).
- **Links**: Each has the three keys of a resource in a study plan. `resource_type` is one of the types below, in lowercase. A topic has at most three links for each learning style and no URL twice. Put the best ones first: a caller who names no learning style gets the first three and no sign that there are more.
  - `visual`: `video`, `diagram`, `infographic`.
  - `auditory`: `podcast`, `lecture`, `audio-course`.
  - `read_write`: `article`, `textbook`, `documentation`.
  - `kinesthetic`: `exercise`, `lab`, `coding-challenge`.
- **URL**: An absolute `http` or `https` address without a user name. Private addresses and all ports are allowed. An internationalized host name needs its `xn--` form. The service percent-encodes the URL and changes nothing else.
- **Your check**: The service does not open the links, not even with `RESOURCE_LINK_CHECK=true`. Look at each page yourself.
- **No secrets**: Every caller that may read the curriculum or request a plan sees the links. Leave out addresses that contain a password, a key or a signature.
- **Topics without links**: `validate-graph` [names them](#validating-a-curriculum). Their plans have the links of the model, unless the topic has an [approved explanation](#approved-explanations) or you set [`RESOURCE_LINK_APPROVED_ONLY=true`](configuration.md#response-and-resource-link-settings).
- **A file of your own**: If somebody else maintains the curriculum, keep your links in a second array and join the files with `jq -s add curriculum.json links.json > graph.json`.

Versions before 0.9.0 refuse a file with approved links. See [Curriculum rollout](operations.md#curriculum-rollout).

### Approved Explanations

The object of a topic can also have an `explanation`, a short text about the topic that you wrote or checked. A topic has one object for both its text and its links. The object needs `topic` and at least one of `explanation` and `resources`, so this is a complete file:

```json
[
  {
    "subject": "Recursion",
    "relation": "depends_on",
    "object": "Functions"
  },
  {
    "topic": "Functions",
    "explanation": "A function is a named piece of code. It takes values, does one job and can give back a result."
  },
  {
    "topic": "Recursion",
    "explanation": "A recursive function solves a problem with a smaller copy of the same problem. A base case ends the calls.",
    "resources": [
      {
        "title": "Recursion, step by step",
        "url": "https://example.com/recursion",
        "resource_type": "video"
      }
    ]
  }
]
```

A study plan then has this text, unchanged, with `"explanation_source": "approved"`. The [study order](api.md#post-apiv1topicsorder) and the [next topics](api.md#post-apiv1topicsnext) return it as `explanation` without calling a model, over HTTP and MCP.

- **Form**: One paragraph of plain text with 1 to 1,000 characters (Unicode code points). Spaces at both ends are removed. Line breaks, also U+2028 and U+2029, and other control characters are refused, and so are format characters, except the two joiners U+200C and U+200D, which Persian, Indic scripts and joined emoji need, but not several in a row, and the flags of England, Scotland and Wales. Other characters that nobody can see are refused by the same rules as in [names](#node-naming), also in the `title` of a link.
- **Quotation marks**: Write a quotation mark inside a text as `\"`, or use « » or “ ”. The quotation marks around keys and texts must be straight ones (`"`), which word processors often replace.
- **What to write**: Write what the topic is, not why it matters for another one: the same text appears in every plan.
- **Length**: Two or three sentences, about 250 characters, are enough. Long texts make the study order of a whole course so long that an assistant may not see all of it.
- **Where to start**: Start with the topics that most others need. In the example curriculum, 20 of 130 texts cover two thirds of all items in plans for one topic. `validate-graph` [names the topics without a text](#validating-a-curriculum).
- **Drafts**: You can copy a text from a plan as a draft. It stays a text of the model until somebody who knows the subject has checked it.
- **Assistants**: The MCP tools ask the assistant to give the text whole, but a language model can still shorten or reword it. An application that must show the exact text takes it from the answer of the HTTP API. An assistant can also translate the text for a learner who writes in another language, and nobody approved that translation. There is no field for one text in several languages, so write the texts in the language of your learners.
- **Files of others**: Read a curriculum from somebody else before you use it. Learners and assistants see its texts.
- **Links**: A topic with an approved explanation has no links of the model. Add approved links if it should have some.
- **The model**: Approved explanations are never sent to the model provider. If all topics of a plan have one, or are mastered, the plan calls no model and works [without a model account](../README.md#without-a-model-account). If another topic needs a text and the model does not give a usable reply, the whole plan fails. Without a model account that is HTTP 502 `upstream reasoning failed`, and the log names the topic that you asked for, not the ones that lack a text. Look for it and its prerequisites in `topics_without` of [`validate-graph`](#validating-a-curriculum), and ask for the [study order](operations.md#study-order-without-a-plan) until all have a text.

Versions up to 0.11.0 refuse a file with approved explanations. See [Curriculum rollout](operations.md#curriculum-rollout).

### Validation Rules

Startup, reload, and `validate-graph` share the same curriculum validation rules.

- **Strict JSON Array Structure**: The payload must consist of a single top-level JSON array. Non-whitespace data after the closing bracket within the byte limit triggers `graph must contain exactly one JSON array`, which names no line: look at the end of the file. If the decoder reaches the byte limit before detecting trailing data, any additional byte triggers `decode graph: graph exceeds 8388608 bytes`.
- **Error Position**: An error about one tuple names its index, counted from zero, and the line on which its object starts, for example `tuple 41 at line 44 is a self loop`. Errors about the whole graph (a cycle, no tuples, the byte or tuple limit, the end of the array) name no tuple. The distinct node limit names the tuple and line. An error about [approved links](#approved-links) starts with `entry` instead of `tuple`. The index counts both kinds of objects.
- **Invalid JSON**: The error also names the line of the mistake, for example `decode graph tuple 41 at line 44: invalid JSON syntax in line 52: a comma is missing`, and does not repeat text of the file. It says `tuple` for both kinds of objects.
  - The words behind the line say what is wrong with it: `a comma is missing`, `a comma too many`, `a colon is missing`, `a text is missing`, `a text does not end on that line` (no quotation mark at its end, or a line break in it), `a text contains a tab`, `JSON has no comments`, `keys and texts need quotation marks (")`, `a quotation mark inside a text must be written as \"`, `a backslash inside a text must be written as \\` and `quotation marks around keys and texts must be straight ones (")`. For any other mistake the error ends with the line.
  - For a comma too many, this is the line of the comma. For a missing comma, it is the line where the comma belongs.
  - A file that is cut off gives `the file ends too early, in line %d`, with the last line that is not blank. An empty file, or one with only blank lines, gives it with line 1.
  - A file with a byte order mark gives `graph starts with a byte order mark; save the file as UTF-8 without BOM`.
- **Exact Keys**: A tuple has the keys `subject`, `relation` and `object`, in this spelling and each at most once. An object whose first key is `topic`, `resources` or `explanation` holds the [approved links](#approved-links) and the [approved explanation](#approved-explanations) of a topic instead. Other keys and other cases, such as `Subject`, are rejected with `tuple %d at line %d has an unknown key %.64q`, and a second `object` with `tuple %d at line %d has a repeated key %q`. An escaped key counts as the key it spells. A value that is not a text, such as a number, gives `tuple %d at line %d has a wrong type at /subject`, and a tuple written as a list gives `tuple %d at line %d must be an object`.
- **Non-Empty Content**: The file must contain at least one tuple (`graph must contain at least one tuple`).
- **Non-Empty Fields**: After whitespace trimming, `subject`, `relation`, and `object` must all be non-empty strings (`tuple %d at line %d has an empty subject`, `empty relation` or `empty object`, the first empty one in that order).
- **Permitted Relations**: The `relation` field must strictly match either `"depends_on"` or `"is_a"` (`tuple %d at line %d has unsupported relation %q, use depends_on or is_a`).
- **No Self Loops**: A tuple cannot reference the same concept as both subject and object. Violations trigger `tuple %d at line %d is a self loop`.
- **Deduplication**: The loader validates and indexes tuples as it reads them. Repeated triples with identical trimmed fields count toward the input tuple limit and are stored once at their first occurrence.
- **Acyclic Prerequisite Structure**: Both `depends_on` and `is_a` edges must form a directed acyclic graph (DAG). Cyclic prerequisite dependencies are rejected at startup with `graph contains a prerequisite cycle: <path>` (for example, `graph contains a prerequisite cycle: B -> C -> B`: B needs C, and C needs B). Remove or turn round the relation that is wrong.
  - Traversal evaluates starting nodes in sorted order and rotates the cycle to its smallest node to report the path deterministically.
  - Diagnostics show at most 16 nodes and truncate node names exceeding 64 runes with an ellipsis, reporting total node count when nodes are omitted.
- **Canonical Node Name Uniqueness**: Distinct node names may not share the same canonical form. See [Node Naming](#node-naming).
- **Addressable Node Names**: The name rules are in [Node Naming](#node-naming). Violations fail startup validation reporting the tuple index, line, field (`subject` or `object`), a quoted prefix of at most 64 runes, and the violated rule (`tuple %d at line %d subject %.64q contains a comma`, `contains a control character`, `contains a format character, which is invisible and can be deleted`, `contains the invisible character U+%04X as character %d, which must be deleted`, `contains a line or paragraph separator`, `contains a replacement character`, or `exceeds 128 runes`). The number of an invisible character counts from one, without spaces at the start. An editor that shows invisible characters, or the search for its code, finds it. A replacement character nearly always means that the file is not saved as UTF-8: save it again with that encoding.
- **Approved Links and Explanations**: Every violation of the rules for [approved links](#approved-links) and [approved explanations](#approved-explanations) is an error. After `entry %d at line %d` it says:
  - For the object: `names the topic %.64q, which no tuple has`, `is a second entry for the topic %.64q, put its explanation and its resources into one`, `has an empty topic`, `has no resources`, `has more than 3 resources for the learning style %s`, `has an unknown key %.64q`, `has a repeated key %.64q`, or `has a wrong type at %s`, for example at `/resources/0/title`.
  - For one link, counted from zero: `resource %d has an empty title`, `title exceeds 200 runes`, `has an unknown resource_type %.64q; allowed: video, diagram, infographic (visual); ...` (the types of each learning style, as listed under [Approved links](#approved-links), separated by `;`), `repeats the url of another resource of this topic`, or `url must be an absolute http or https URL without a user name, with a host of ASCII letters, digits and hyphens, valid percent-encoding and at most 2048 characters after encoding`. In `title` and `url`, control, format and replacement characters are refused as in node names.
  - For the explanation: `has an empty explanation`, `explanation has %d characters, at most 1000 are allowed`, or `explanation contains a control character` (or `a format character, which is invisible and can be deleted`, `the invisible character U+%04X as character %d, which must be deleted`, `a replacement character`, `a line or paragraph separator`). An explanation with an empty list of `resources` gets `has no resources`: leave the key out.
  - A URL is never repeated, not even one in the wrong field, because it can contain a password. An explanation is not repeated either.

### Curriculum Limits

The limits are inclusive. The raw byte count includes leading, embedded, and trailing whitespace and the encoded bytes of Unicode characters and escapes. The tuple count includes duplicates, but not the objects with approved links or explanations. The concept count includes distinct subjects and objects together.

| Limit | Supported maximum | [Embedded seed](../internal/graph/seed.json) | [Computer science example](../examples/graphs/computer-science.json) |
|---|---:|---:|---:|
| Raw bytes | 8,388,608 (8 MiB) | 1,906 | 13,308 |
| Input tuples | 50,000 | 20 | 173 |
| Distinct concepts | 20,000 | 23 | 130 |
| Longest chain (concepts) | 20,000 | 6 | 12 |

Cycle detection, prerequisite queries, and the longest-chain summary use iterative traversal. A chain may contain every concept in the graph, up to 19,999 prerequisite edges. Startup, reload, and `validate-graph` reject files that exceed a limit.

Plan generation also checks the [curriculum prompt budget](configuration.md#curriculum-prompt-budget) against the extracted neighborhood and the prerequisite orders for the requested topics. An accepted file can produce a plan request that exceeds those limits.

### Validating a Curriculum

The CLI provides a `validate-graph` subcommand to verify curriculum files without starting the HTTP or MCP server:

```sh
axiom-server validate-graph <file>
```

- **Execution**: Runs the startup loader (`graph.Load`) before configuration parsing. Requires no `AXIOM_INTERNAL_TOKEN`, AWS credentials, or model provider configuration. From an archive, run `./axiom-server validate-graph <file>`. With the published image, use the command in [Without a Model Account](../README.md#without-a-model-account).
- **Output**: On successful validation, writes a JSON summary object to standard output (`stdout`) and exits 0:
  - `concepts`: Total count of unique concept nodes.
  - `relations`: Object mapping each relation type (`depends_on`, `is_a`) to its occurrence count, `0` for a type without tuples, so both keys are always present. Both `depends_on` and `is_a` edges count as prerequisite dependencies.
  - `roots`: Alphabetically sorted array of concept names that have no prerequisites (nodes with zero outgoing prerequisite edges).
  - `longest_chain`: Array of concept names representing one longest prerequisite chain in topological study order, ending with the concept that requires them. Ties between equal-length chains are resolved deterministically by sorted concept names.
  - `approved_links`: Only for a file with [approved links](#approved-links). `topics` and `links` count the topics with links and all their links. `topics_without` is the sorted array of concept names that have none.
  - `approved_explanations`: Only for a file with [approved explanations](#approved-explanations). `topics` counts the topics with a text, and `topics_without` is the sorted array of concept names that have none.
  - `warnings`: Array of findings that do not make the file invalid, `[]` when there are none. See [Similar Names](#similar-names).
- **Failure**: On validation failure, prints the loader error message to standard error (`stderr`) and exits with code 1.

Example output for the embedded seed:

```json
{"concepts":23,"relations":{"depends_on":17,"is_a":3},"roots":["Arrays","Functions","Pointers","Variables"],"longest_chain":["Variables","Objects","Classes","Abstract Classes","Interfaces","Design Patterns"],"warnings":[]}
```

#### Similar Names

`validate-graph` warns about two concept names that are one added, removed or replaced character apart, because one wrong letter splits a topic in two: `{"kind":"similar_names","names":["Loop","Loops"]}`. Such names can be right (the example curriculum has `HTTP` and `HTTPS`), so the exit code stays 0.

- Names are compared in their [canonical form](#node-naming): capital letters and repeated spaces do not count, a missing space does (`Data base`, `Database`).
- Two names that differ only in character width, another compatibility form or the script of their digits give a warning at any length (`m²`, `m2`; `الدرس ٢`, `الدرس 2`). A caller who types a third form finds neither.
- Other names under four characters are not compared.
- Names that differ only in a digit are a series and give no warning (`Algebra 1`, `Algebra 2`), also with the Chinese numerals 一 to 十. Roman numerals are letters and give one (`Calculus I`, `Calculus II`).
- Two swapped letters and a different article are not found (`Loop`, `Lopo`; `Reconquista`, `La Reconquista`). Read `roots` for them: a topic there that should have prerequisites is often a second spelling.
- Each pair appears once, sorted by name, and the list ends after 100 pairs.
- Startup and reload do not look for similar names.

#### Reading the Relations

Validation refuses a reversed relation only if it closes a cycle. Most do not, such as `Functions` needs `Recursion`: the file is valid, and learners get the topics in the wrong order. Somebody who knows the subject has to read the relations. With `jq`, the first command prints each one as a sentence, and the second draws them all as a Mermaid diagram. Without `jq`, ask whoever runs the service for the output.

```sh
jq -r '.[] | select(.subject) | if .relation == "is_a" then "\(.subject) is a kind of \(.object)" else "\(.subject) needs \(.object)" end' graph.json
jq -r '[.[] | select(.subject)] | ([.[] | .subject, .object] | unique) as $n | "graph TD", ($n | to_entries[] | "  n\(.key)[\"\(.value | gsub("\"";"#quot;"))\"]"), (.[] | . as $t | "  n\($n | index($t.object)) --> n\($n | index($t.subject))")' graph.json
```

To see the picture, paste the output of the second command into a Markdown file or a comment on GitHub, between a line with ` ```mermaid ` and a line with ` ``` `. Each arrow leads from a topic to one that builds on it.

## Example Computer Science Curriculum

The repository ships an optional larger curriculum in [examples/graphs/computer-science.json](../examples/graphs/computer-science.json). It is also bundled into the runtime container image at `/usr/share/axiom-engine/graphs/computer-science.json`.

This curriculum covers six core subject areas:
- Programming fundamentals (variables, control structures, functions)
- Object-oriented programming (encapsulation, inheritance, polymorphism, design patterns)
- Data structures and algorithms (arrays, trees, graphs, sorting, dynamic programming)
- Databases (relational algebra, SQL, indexing, transactions, ACID properties)
- Operating systems (processes, threads, synchronization, memory management)
- Computer networking (OSI model, sockets, TCP, UDP, HTTP, HTTPS)

Curriculum summary:
- **Concepts**: 130 unique concept nodes.
- **Relations**: 173 total relations (154 `depends_on`, 19 `is_a`).
- **Roots**: `Number Systems`, `Sets`, `Variables`.
- **Longest Chain**: 12 concepts in topological study order: `Variables` → `Pointers` → `Memory Allocation` → `Operating Systems` → `Processes` → `Threads` → `Synchronization` → `Interprocess Communication` → `Sockets` → `TCP` → `HTTP` → `HTTPS`.

Set `MAX_MASTERED_TOPICS` to at least the number of topics in your curriculum; the default (`500`) fits the shipped curricula.

## Cognitive Shadow States

The `GET /api/v1/tutor/student/:student_id/cognitive-graph` endpoint evaluates a student's concept deficits against the knowledge graph to produce a filtered Cognitive Shadow Graph.

### State Definitions

| State | Condition | Meaning |
|---|---|---|
| `failed` | Concept is present in the `topics` query parameter. | Direct evidence of assessment failure. |
| `mastered` | Concept is present in the `mastered` query parameter. | Explicitly mastered concept. |
| `learning` | Concept is an upstream prerequisite of a failed concept (computed via `GetPrerequisiteChain`), but was not explicitly failed or mastered. | Latent prerequisite deficit requiring reinforcement. |
| `unassessed` | Concept is present in the filtered connected subgraph with no failure, prerequisite, or mastery evidence. This is also the answer when `mastered` is left out. | Unassessed concept in local concept neighborhood. |

### Computation Algorithm

The shadow graph is generated by `GenerateCognitiveShadow` in `internal/graph/memory.go` through the following procedure:

1. **Populate Concept Sets**:
   - `failedSet`: Hash set of all topics in `topics`.
   - `masteredSet`: Hash set of all topics in `mastered` (when supplied).
   - `learningSet`: For each topic in `topics`, perform a post-order depth-first traversal (`GetPrerequisiteChain`) following outgoing `depends_on` and `is_a` edges. Add all discovered prerequisites that are not in `failedSet` to `learningSet`.
2. **Seed Selection**:
   - If `target_topic` is specified in the query parameters, set the BFS traversal seed to `[target_topic]`.
   - If `target_topic` is omitted, set the BFS traversal seeds to all `topics`.
3. **Depth-1 Local Subgraph Extraction**:
   - Run a breadth-first search (`GetLocalSubgraph(seeds, 1)`) following both forward and reverse edges. Collect every edge that touches a seed or one of its direct neighbors. Concepts up to two steps from a seed can therefore appear.
4. **Orphan Node Pruning**:
   - Only concepts that appear as either `source` or `target` in at least one edge in the depth-1 subgraph are retained in the `nodes` output. Disconnected concepts are pruned.
5. **State Assignment** (the first match wins):
   - In `failedSet` -> `"failed"`, in `masteredSet` -> `"mastered"`, in `learningSet` -> `"learning"`, otherwise `"unassessed"`.
6. **Deterministic Output Sorting**:
   - Sort `nodes` alphabetically by `id`.
   - Sort `edges` lexicographically by `source`, `target`, and `relation`.
