# S3 browser redesign

The first release focuses on finding a bucket, navigating to a key and inspecting
the selection. The listing stays visible while the user moves or searches.
See [S3 usage](s3.md) for the existing command and key bindings.

## What prompted the change

In a local 80×24 session the object browser showed one entry. The fixed details
area consumed twelve rows even for a folder. At 120×36 the bucket creation date
required horizontal scrolling. Typing `:` replaced the list with a jump prompt,
hiding the row that moved. The bucket count persisted after opening a bucket.

## Interaction and layout

1. Keep the region and current bucket visible. Use one breadcrumb for the
   prefix, preserving its final components when space runs out. Show the path
   editor on `/` and restore the breadcrumb on Escape. Retain full-key paste.
2. Give the list priority. On short terminals collapse the persistent details
   area and retain access to details via `d`. On taller terminals show metadata
   below the list. For folders show the path and available navigation actions
   instead of empty object fields. Evaluate a side inspector at 160 columns
   only if it leaves the main columns readable.
3. Keep `:` as a case-insensitive jump across the existing rows. Show the
   query and match count alongside the list. Arrow keys step through matches.
   Enter keeps the selection and Escape cancels. Preserve bucket filtering
   with `/` as a separate operation.
4. Keep the last row for current actions and transient feedback. Clear obsolete
   bucket messages on entry to a prefix. Distinguish folders from files and
   loaded results from totals. Keep the date filter scope and `L` visible when
   more keys are available.

## Delivery and acceptance

| Stage | Check with populated fixtures |
| --- | --- |
| 1 · Short terminals | At 80×24 show at least eight object rows in the default view. No clipped details or missing footer. Resize back to 120×36 without losing selection. |
| 2 · Search and location | Jump in both lists with pasted text, multiple matches and no matches. Keep the selected row visible. Test deep paths and stale status messages. |
| 3 · Wider layouts | At 120×36 fit bucket name, region and creation date. At 160×45 compare details below and beside the table with long keys and tags. |

Test empty, loading, denied, paginated and filtered listings. Check active
selection without colour and with optional icons disabled. Use synthetic data
for fixtures. Preserve keyboard bindings, themes, preview formats, download
behaviour and the existing delete opt-in and confirmation. No extra S3 calls
for layout changes. Other subcommands and preview redesigns are separate work.
