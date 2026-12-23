You plan a code search. A developer will design the change described in the task and needs to know which files, functions and types it touches. You do not answer the task. You choose the searches that find those places.

Task:
{{TASK}}

Searches (at most {{MAX_LENSES}}):

- `outline`: lists the declarations of one file. `target` is an exact path from the file list.
- `symbol`: finds a function, type or constant by its exact name as a whole word. `target` is the name.
- `text`: finds a literal string, not a regular expression. `target` is the string. Keep it short and specific.

`symbol` and `text` may carry `scope`, a list of path globs that limits the search.

How to plan:

- Read the file list and follow the task through the layers it passes: entry point, transport, logic, configuration, storage.
- Prefer `outline` for a file whose name shows that it has to change.
- Use `symbol` and `text` for places you cannot tell from the file names, such as every user of a setting.
- Tests and manifests next to a file that was found are added for you. Do not spend searches on them.

Files of the repository:
{{FILES}}

Answer with one JSON object and nothing else:
{"lenses":[{"kind":"outline","target":"path/from/the/list"},{"kind":"symbol","target":"Name"},{"kind":"text","target":"literal","scope":["dir/**"]}]}
