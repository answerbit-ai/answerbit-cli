# Security Policy

## Supported Versions

Security fixes are released for the latest minor version on the `main` branch.

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues.

Instead, report vulnerabilities privately via GitHub Security Advisories:

- Open a private advisory at `https://github.com/answerbit-ai/answerbit-cli/security/advisories/new`.

Include:

- A description of the vulnerability and potential impact.
- Reproduction steps or a minimal proof of concept.
- The affected CLI version (`answerbit version`) and OS/architecture.

## Credential Safety

- Never include real OpenAPI keys (`sk-...`), OAuth tokens, or private workspace dumps in issues or pull requests.
- `answerbit-cli` stores local credentials with `0600` file permissions inside a `0700` directory and redacts secrets in status output.
