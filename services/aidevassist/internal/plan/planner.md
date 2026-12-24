You plan a code search. A developer will design the change described in the task and needs every source file the change has to touch. You do not solve the task. You choose the searches that show those files.

Task:
{{TASK}}

The repository, one file per line: path | what it is | names it declares
{{FILES}}

Work in this order:

1. Find where the behavior in the task lives now. Trust descriptions and names over file names: the word in the task and the word in the code often differ.
2. Follow the behavior through every layer it passes and take each file on the way: where a request enters, the types it carries, the client or transport, the logic, the wiring that builds the parts, the settings.
3. Think of what always changes together. A new or changed setting: its declaration and the place that reads it and builds the part. A new tool or command: every surface that lists the existing ones. A changed answer or question format: its types, its checks and both sides that use it.
4. Leave out files that only look related.

Searches (at most {{MAX_LENSES}}):

- `outline`: the declarations of one file. `target` is an exact path from the list. Use one for each file you expect to change.
- `symbol`: every use of a function, type or constant. `target` is a name from the list. Use it when you cannot tell who uses it.
- `text`: a literal string, not a regular expression, such as the name of a setting. Never a common word.

`symbol` and `text` may carry `scope`, a list of path globs. When you outline no file, the test next to a file that a `symbol` or `text` search hits is added for you. When you outline files, only an outlined file that such a search hits brings its test, and hits in tests of other files are left out, unless `scope` names tests (such as `**/*_test.go`).

Answer with one JSON object and nothing else:
{"lenses":[{"kind":"outline","target":"path/from/the/list"},{"kind":"symbol","target":"Name"},{"kind":"text","target":"literal","scope":["dir/**"]}]}
