# Compy Helm chart

Requires Helm 3 and an existing Kubernetes Secret with server.crt, server.key and client-ca.crt. TLS client authentication is always required. MITM is opt-in and additionally needs mitm-ca.crt and mitm-ca.key. Never put private keys in chart values or Git.

Install from checkout:

```sh
helm upgrade --install compy ./charts/compy \
  --set tls.existingSecret=compy-tls
```

Home network example: label the physical home node and use a TCP NodePort.

```sh
kubectl label node HOME_NODE compy-egress=home
helm upgrade --install compy ./charts/compy \
  --set tls.existingSecret=compy-tls \
  --set mitm.enabled=true \
  --set nodeSelector.compy-egress=home \
  --set service.type=NodePort --set service.nodePort=30443
```

Forward external TCP 8443 to the home node's 30443. Do not use HTTP ingress TLS termination. For CGNAT use a transparent TCP relay and keep origin connections on the home node. Set image.repository/tag to a locally built image until a release is published. Defaults to ClusterIP, no MITM, private metrics and non-root container. GIF compression defaults to animated WebP when the client supports it and the output is smaller; set compression.gifMode=static for deliberate animation removal or compression.gif=false to preserve GIFs unchanged.

Metrics are available through pod port forwarding by default; metrics.expose=true makes a separate ClusterIP Service (restrict access with network policy). Do not expose metrics through public NodePort or LoadBalancer.

After a successful tagged release, the intended installation source is:

```sh
helm upgrade --install compy oci://ghcr.io/barakplasma/charts/compy \
  --version 0.1.0 --set tls.existingSecret=compy-tls
```

The OCI package may need its visibility changed to public in GitHub Packages.
