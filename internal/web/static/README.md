# Files that the dashboard serves

`style.css` is ours. `htmx.min.js` is a copy from another project:

| | |
| --- | --- |
| Project | [htmx](https://github.com/bigskysoftware/htmx) |
| Version | 2.0.11, from <https://registry.npmjs.org/htmx.org/-/htmx.org-2.0.11.tgz>, `package/dist/htmx.min.js` |
| License | Zero-Clause BSD, in `htmx.LICENSE` |
| SHA-256 of `htmx.min.js` | `d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717` |
| SHA-256 of `htmx.LICENSE` | `d3d2456f76414f2456104660ebd65aff1c04cd7966b942bdabd63f3cdb316a38` |

A test compares the checksums, so a changed file fails the build.

`govulncheck` doesn't look at this file. Someone has to watch the project's [releases](https://github.com/bigskysoftware/htmx/releases) for security fixes. To update it, replace the file, then this table and the checksums in `static_test.go`, and run `make test-browser`.

The settings for htmx are in `../pages/layout.html`. They keep it from saving pages, which have student names in them, in the browser, and from running code that is in a page.
