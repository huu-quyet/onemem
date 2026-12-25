# OneMem documentation

Find the page for your task below. Every page is a guide for people who use or
run OneMem. The machine-readable contracts live in [`api/`](../api).

## I want to try OneMem

- [Getting started](getting-started.md): build the binary, start a server on your machine, store a message, recall it, and connect Claude Code or Python.

## I am connecting an agent or an application

- [Client contract](client-contract.md): which calls to make, how identity works, and how to handle failures.
- [HTTP API](api.md): endpoints, headers, error codes and limits.
- [SDKs](sdk.md): the Go, Python and TypeScript clients.
- [OpenAPI contract](../api/openapi.yaml): the complete request and response shapes.
- [Event format](../api/event-v1.schema.json): the structure of an event, and [example events](../api/fixtures).

## I am choosing how people and services sign in

- [Identity modes](identity-modes.md): `embedded`, `federated` or `hub_managed`, tokens, scopes, service principals, groups and SCIM.

## I am configuring or running a server

- [Configuration](configuration.md): every environment variable, the memory policy file, and project policies.
- [Operations](operations.md): deployment, migrations, backup and restore, health checks, monitoring and the incident runbook.
- [Model endpoints](local-dev-models.md): optional chat, embedding and rerank models, including local servers.

## I am upgrading

- [Changelog](changelog.md): changes that affect people who run the server or call the API.
- [Operations, upgrade section](operations.md#9-upgrade): the upgrade steps.

## Conventions

- Commands are shown for a Unix-style shell. On Windows, use Git Bash or translate the environment variable syntax.
- Placeholders such as `<token>` and `change-me` must be replaced with your own values. Never commit a real token, password or key.
