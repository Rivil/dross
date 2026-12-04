On azure-devops, surface these in place of the auth bullets above:

- `remote.auth_scheme` — on azure-devops an empty scheme sends HTTP Basic with an empty user and the PAT; `bearer` sends an Entra ID token instead, and `private-token` and `basic` have no effect there (`dross doctor` flags them).
- `remote.auth_user` — azure-devops ignores it — its Basic credential has an empty user — and `dross doctor` flags one that is set.
- `remote.api_version` — azure-devops only: the `api-version` sent on every call. Empty means `7.1`, which Azure DevOps Services takes; an Azure DevOps Server caps it by release — `5.0` for Server 2019, `6.0` for 2020, `7.0` for 2022.

The org/collection, project and repo all derive from `remote.url` around its `_git` segment, so there is no identity field to set. `remote.api_base` is the org URL (`https://dev.azure.com/<org>`, or `https://<org>.visualstudio.com` on a legacy host) or, on a Server, the collection URL (`https://<host>/tfs/<collection>`). An on-prem TFS reachable only over plain http stays refused: dross sends a token over https alone, and `allow_hosts` widens the set of hosts, never the scheme.
