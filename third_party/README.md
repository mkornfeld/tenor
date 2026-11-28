# third_party

Source kept in this repository so the build does not depend on an upstream repository
staying available, and so it can be patched here when Tenor needs a change.

| Directory | Module | Version | License | Source |
|---|---|---|---|---|
| `norma/` | `github.com/Autumn-27/norma` | v0.4.11, unmodified | Apache-2.0 (`norma/LICENSE`) | `github.com/BaaRai/Norma` |

`go.mod` points the module at this directory with a `replace` directive. Record any local
change to a directory in this table.
