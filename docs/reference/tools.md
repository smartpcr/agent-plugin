---
title: Tools
---

# Tools

Generated from the tool registry of a headless launch with one agent per shipped preset (the minimal preset once per shell backend, so both bash and pwsh are listed) by `go -C src/harness generate ./tools/catalog`. Do not edit by hand.

| Tool | Origin | Reach | Disclosure | Effects |
|---|---|---|---|---|
| [`apply_patch`](#apply_patch) |  | both | full | files |
| [`bash`](#bash) |  | both | full | files, network, process |
| [`edit`](#edit) |  | both | full | files |
| [`glob`](#glob) |  | both | full | none |
| [`grep`](#grep) |  | both | full | none |
| [`job_kill`](#job_kill) |  | both | full | process |
| [`job_list`](#job_list) |  | both | full | none |
| [`job_output`](#job_output) |  | both | full | session |
| [`list_mcp_resource_templates`](#list_mcp_resource_templates) |  | both | full | network |
| [`list_mcp_resources`](#list_mcp_resources) |  | both | full | network |
| [`plugin_manager`](#plugin_manager) |  | both | full | files, process, session |
| [`pwsh`](#pwsh) |  | both | full | files, network, process |
| [`read`](#read) |  | both | full | none |
| [`read_image`](#read_image) |  | both | full |  |
| [`read_mcp_resource`](#read_mcp_resource) |  | both | full | network |
| [`skill`](#skill) |  | both | full | none |
| [`write`](#write) |  | both | full | files |

## apply_patch

```text
Add, update, delete and move several files in one call. The input is a patch:
*** Begin Patch
*** Add File: <path>
+<line>
*** Delete File: <path>
*** Update File: <path>
*** Move to: <new path>   (optional)
@@ <a line before the change>
 <context line>
-<removed line>
+<added line>
*** End Patch
Every hunk is checked before any file changes; the files are then changed in order, and a failure stops the rest without undoing what was done.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "input": {
      "type": "string"
    }
  },
  "required": [
    "input"
  ],
  "additionalProperties": false
}
```

## bash

```text
Run a bash command in your persistent shell, under the session's sandbox policy. The shell starts in the session's working directory on your first call; the directory, variables and functions carry to your next calls, which run one at a time in order. restart starts a fresh shell first. timeoutMs: default 300000, at most 600000; it counts from the call's arrival, including waiting for your earlier calls; a command past it is interrupted, and the result says whether the shell was kept or reset. The result is JSON: outcome, exitCode, cwd, output (its tail when cut), shellState.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "command": {
      "type": "string",
      "description": "the command to run in the persistent shell"
    },
    "timeoutMs": {
      "type": "integer",
      "description": "optional timeout in milliseconds",
      "minimum": 0
    },
    "restart": {
      "type": "boolean",
      "description": "close the shell and start a fresh one before running the command"
    }
  },
  "required": [
    "command"
  ],
  "additionalProperties": false
}
```

## edit

```text
Replace literal text in a file. old_string must occur exactly once unless replace_all is true; include enough surrounding lines to make it unique. Line endings are matched and kept as the file has them.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "file_path": {
      "type": "string"
    },
    "old_string": {
      "type": "string"
    },
    "new_string": {
      "type": "string"
    },
    "replace_all": {
      "type": "boolean"
    }
  },
  "required": [
    "file_path",
    "old_string",
    "new_string"
  ],
  "additionalProperties": false
}
```

## glob

```text
Find files by path pattern ("**/*.go", "src/*.ts"), newest first. Hidden and ignored files are included; version-control directories are not. At most 100 paths and 51200 bytes are returned; use offset to page.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "pattern": {
      "type": "string"
    },
    "path": {
      "type": "string"
    },
    "offset": {
      "type": "integer",
      "minimum": 0
    }
  },
  "required": [
    "pattern"
  ],
  "additionalProperties": false
}
```

## grep

```text
Search file contents with a regular expression (Go RE2 syntax; start with (?i) to ignore case). Hidden, ignored and binary files are skipped. output is lines (matching lines, grouped by file), files (matching files) or count (matches per file). At most 250 results, 2000 bytes a line and 51200 bytes in all are returned; use offset to page.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "pattern": {
      "type": "string"
    },
    "path": {
      "type": "string"
    },
    "include": {
      "type": "string"
    },
    "output": {
      "type": "string",
      "enum": [
        "lines",
        "files",
        "count"
      ]
    },
    "offset": {
      "type": "integer",
      "minimum": 0
    }
  },
  "required": [
    "pattern"
  ],
  "additionalProperties": false
}
```

## job_kill

```text
Stop one of your background jobs; it settles once its work has stopped.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "job_id": {
      "type": "string"
    },
    "reason": {
      "type": "string"
    }
  },
  "required": [
    "job_id"
  ],
  "additionalProperties": false
}
```

## job_list

```text
List your background jobs, one per line: id, kind, status, label. Jobs and terminals end with the host: none survives a restart.
```

Parameters:

```json
{
  "type": "object",
  "additionalProperties": false
}
```

## job_output

```text
Read a background job's output since your last read, then its status. With wait, block until the job finishes, timeout_ms passes or the user sends a message. The first read after the job finished carries its result.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "job_id": {
      "type": "string"
    },
    "wait": {
      "type": "boolean"
    },
    "timeout_ms": {
      "type": "integer"
    }
  },
  "required": [
    "job_id"
  ],
  "additionalProperties": false
}
```

## list_mcp_resource_templates

```text
List the resource URI templates offered by connected MCP servers. Omit server to list every server.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "server": {
      "type": "string"
    },
    "cursor": {
      "type": "string"
    }
  },
  "additionalProperties": false
}
```

## list_mcp_resources

```text
List the resources (documents by URI) offered by connected MCP servers. Omit server to list every server.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "server": {
      "type": "string"
    },
    "cursor": {
      "type": "string"
    }
  },
  "additionalProperties": false
}
```

## plugin_manager

```text
Read the plugins of this harness. action=list reports each plugin the host runs or holds, its state, grants and tools; action=inspect with an absolute dir reports what that plugin directory would ask for (manifest, digest, problems). action=attach with an absolute dir asks the owner to consent and then runs that plugin in this session only; action=detach with its id stops it. Nothing is installed.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": [
        "list",
        "inspect",
        "attach",
        "detach"
      ]
    },
    "dir": {
      "type": "string"
    },
    "id": {
      "type": "string"
    }
  },
  "required": [
    "action"
  ],
  "additionalProperties": false
}
```

## pwsh

```text
Run a pwsh command in your persistent shell, under the session's sandbox policy. The shell starts in the session's working directory on your first call; the directory, variables and functions carry to your next calls, which run one at a time in order. restart starts a fresh shell first. timeoutMs: default 300000, at most 600000; it counts from the call's arrival, including waiting for your earlier calls; a command past it is interrupted, and the result says whether the shell was kept or reset. The result is JSON: outcome, exitCode, cwd, output (its tail when cut), shellState.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "command": {
      "type": "string",
      "description": "the command to run in the persistent shell"
    },
    "timeoutMs": {
      "type": "integer",
      "description": "optional timeout in milliseconds",
      "minimum": 0
    },
    "restart": {
      "type": "boolean",
      "description": "close the shell and start a fresh one before running the command"
    }
  },
  "required": [
    "command"
  ],
  "additionalProperties": false
}
```

## read

```text
Read a text file with numbered lines, or list one level of a directory. Use the read tool — not shell commands like cat, sed, head, or tail — to inspect text files. Use offset and limit to read a line range or continue a large file. At most 2000 lines, 2000 characters a line and 51200 bytes are returned at once; the footer says how to continue.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "file_path": {
      "type": "string"
    },
    "offset": {
      "type": "integer",
      "minimum": 0
    },
    "limit": {
      "type": "integer",
      "minimum": 0
    }
  },
  "required": [
    "file_path"
  ],
  "additionalProperties": false
}
```

## read_image

```text
Look at an image file (PNG, JPEG, WebP or GIF; the content decides the type, not the extension). The image is stored as an attachment and shown to you; an attachment reference is shown again without a new copy.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "file_path": {
      "type": "string"
    }
  },
  "required": [
    "file_path"
  ],
  "additionalProperties": false
}
```

## read_mcp_resource

```text
Read one resource of a connected MCP server by its URI.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "server": {
      "type": "string"
    },
    "uri": {
      "type": "string"
    }
  },
  "required": [
    "server",
    "uri"
  ],
  "additionalProperties": false
}
```

## skill

```text
Load one skill from the skill catalogue by name. The result is the skill's instructions and the files of its bundle; follow them for the task at hand.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "name": {
      "type": "string",
      "minLength": 1
    }
  },
  "required": [
    "name"
  ],
  "additionalProperties": false
}
```

## write

```text
Create a file, or replace a file's whole content. Parent directories are created. Prefer edit or apply_patch to change part of an existing file.
```

Parameters:

```json
{
  "type": "object",
  "properties": {
    "file_path": {
      "type": "string"
    },
    "content": {
      "type": "string"
    }
  },
  "required": [
    "file_path",
    "content"
  ],
  "additionalProperties": false
}
```
