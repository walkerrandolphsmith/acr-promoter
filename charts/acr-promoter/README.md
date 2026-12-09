# acr-promoter Helm chart

Runs [acr-promoter](../../README.md) as a Kubernetes CronJob with Azure
Workload Identity.

```sh
helm install acr-promoter ./charts/acr-promoter -n acr-promoter --create-namespace \
  --set workloadIdentity.clientId=<destination managed identity client ID> \
  --set config.source.registry=example-dev.azurecr.io \
  --set config.source.tenantId=<source tenant ID> \
  --set config.source.clientId=<source app registration client ID> \
  --set config.destination.registry=example-prod.azurecr.io
```

The first install runs in dry-run mode. Check the logs, then:

```sh
helm upgrade acr-promoter ./charts/acr-promoter -n acr-promoter --reuse-values --set config.dryRun=false
```

`values.yaml` documents every value. Everything under `config` is written
verbatim to the promoter's config file, so any option in the README's
configuration reference can be set there. The Terraform outputs
`destination_client_id`, `source_client_id` and `source_tenant_id` map to the
values above.
If the identities come from the Crossplane chart instead, its
[README](../acr-promoter-identity-crossplane/README.md#values-for-the-acr-promoter-chart)
shows where to read the same values.
