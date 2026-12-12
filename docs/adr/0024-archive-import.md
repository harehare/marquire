# ADR-0024: Archive import

`POST /v1/databases/{id}/import` takes a `.zip` or `.tar.gz` (detected by magic bytes) of Markdown files and writes each as a document through the normal data path, so keys, scopes and usage metering apply unchanged.

- Limits: 32 MiB archive, 128 MiB expanded, 5000 files, 900 KiB per document, 512-byte paths, 100 reported issues. Zip bombs, absolute paths, `..` and symlinks are rejected or skipped and reported, never extracted to disk.
- `strip` removes a leading directory; `prefix` prepends one.
- Not done: exporting as Markdown (mq-db stores blocks, not source text; backups are the lossless export) and import from a Git URL.
