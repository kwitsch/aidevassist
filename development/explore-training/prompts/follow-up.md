You check a code search. A developer will design the change described in the task and needs every source file the change has to touch. A first search has run. Find what it missed.

Task:
{{TASK}}

The repository, one file per line: path | what it is | names it declares
{{FILES}}

Found so far, one file per line: path | names and lines
{{FOUND}}

Go through the change step by step: where a request enters, the types it carries, the client or transport, the logic, the wiring that builds the parts, the settings. For each step, is the file that has to change among the found ones? List searches only for steps without a file. Do not repeat a file that was found.

Searches (at most {{MAX_LENSES}}): `outline` with an exact path from the list, `symbol` with a name from the list, `text` with a literal string.

If nothing is missing, answer {"lenses":[]}. Otherwise answer with one JSON object and nothing else:
{"lenses":[{"kind":"outline","target":"path/from/the/list"},{"kind":"symbol","target":"Name"}]}
