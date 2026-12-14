# Cost Management Service Operator

Self-managed cost management helps you understand OpenShift spending without
sending usage reports to a hosted service. Use [Koku](https://github.com/project-koku/koku)
to compare costs across clusters and projects, apply cost models to resource
usage, and track spending over time.

## What the operator manages

The operator deploys the cost management API, web console, and background
workers. It checks connections to your infrastructure, runs database migrations,
and reconciles the application when you change its configuration.

## Set up cost management

1. Install the operator in **AllNamespaces** mode. Complete the prerequisites
   below before creating an instance.
2. Start with the [configuration example](https://github.com/project-koku/koku-service-operator/blob/main/config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml).
   Fill in the endpoints, bucket names, and Secret references for your environment.
   Create one `CostManagementServiceConfig` in the application namespace.
3. Check the resource's status conditions. Once `Available=True`, follow the
   [first-use guide](https://github.com/project-koku/koku-service-operator/blob/main/docs/install/first-use.md)
   to access the service.
4. Configure the separate [Cost Management Metrics Operator](https://github.com/project-koku/koku-service-operator/blob/main/docs/install/cmmo.md)
   on each reporting cluster to upload usage reports to this instance.

## Prerequisites

Provide PostgreSQL with separate application databases for Koku and RBAC,
a Redis-compatible cache, Kafka, S3-compatible storage with the required
buckets, and an OpenID Connect provider. Create the referenced Secrets in
the same namespace as the `CostManagementServiceConfig`.

See the [infrastructure and Secret requirements](https://github.com/project-koku/koku-service-operator/blob/main/docs/install/prerequisites.md)
for database names, credentials, and connection settings.
