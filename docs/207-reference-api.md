---
id: reference-api
title: 'HTTP API reference'
---

import ApiReferenceLink from '@site/src/components/ApiReferenceLink';

# HTTP API reference

The complete OpenAPI reference is available here: <ApiReferenceLink />

> [!TIP]
> The OpenAPI documentation is also integrated into the Strangsible Server, with interactive mode enabled

## Main URIs

| URI                                              | Description                                 |
| ------------------------------------------------ | ------------------------------------------- |
| `/api/v1/login/methods`                          | List the enabled login backends             |
| `/api/v1/login`                                  | Log in and start a session                  |
| `/logout`                                        | Clear the session cookie                    |
| `/me`                                            | Current session identity                    |
| `/health`                                        | Liveness probe                              |
| `/api/docs`                                      | Swagger UI for the versioned API            |
| `/api/v1/projects`                               | Manage projects                             |
| `/api/v1/projects/{project}/hook`                | Synchronize a git-backed project (git hook) |
| `/api/v1/projects/{project}/hosts`               | Manage Hosts of this project                |
| `/api/v1/projects/{project}/hosts/{host}`        | Approve or reject a host's pending SSH key  |
| `/api/v1/projects/{project}/playbooks`           | Manage Playbooks of this project            |
| `/api/v1/projects/{project}/playbook/{name}/run` | Manage runs of a playbook                   |
| `/api/v1/projects/{project}/runs`                | Playbook runs of this project, newest first |
| `/api/v1/projects/{project}/secrets`             | List or store the secrets of a project      |
| `/api/v1/projects/{project}/secret/{name}`       | Manage a stored secret                      |
| `/api/v1/projects/{project/secret/{name}/rotate` | Rotate a versioned secret now               |
| `/api/v1/projects/{project}/ssh-keys`            | Manage SSH private keys of a project        |
