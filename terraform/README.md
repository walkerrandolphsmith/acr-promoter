# Terraform

Two modules create the identities acr-promoter needs. Neither creates a
secret.

| Module | Tenant | Creates |
|---|---|---|
| [`modules/destination`](modules/destination) | The cluster's tenant | A user-assigned managed identity, a federated credential that trusts the promoter's Kubernetes service account, and `AcrPush` on the destination registry. |
| [`modules/source`](modules/source) | The source registry's tenant | An app registration and service principal, a federated credential that trusts the same service account, and `AcrPull` on the source registry. No subscription or resource group roles. |

[`examples/complete`](examples/complete) wires both together with one provider
configuration per tenant and outputs the Helm values to install the chart
with:

```sh
cd terraform/examples/complete
cp terraform.tfvars.example terraform.tfvars   # fill in your tenants and names
terraform init && terraform apply
terraform output -json helm_values > ../../../promoter-values.json
helm install acr-promoter ../../../charts/acr-promoter -n acr-promoter --create-namespace -f ../../../promoter-values.json
```

The cluster needs its OIDC issuer and workload identity enabled
(`az aks update --enable-oidc-issuer --enable-workload-identity`). The person
applying the source module needs rights to create app registrations in the
source tenant and to assign roles on the source registry.
