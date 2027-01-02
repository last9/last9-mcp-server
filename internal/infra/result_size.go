package infra

// maxInfraResultBytes caps a rendered get_hosts or get_kubernetes_workloads
// result. limit bounds the row count, but label values (and the links built
// from them) are unbounded, so only the rendered size bounds model context.
const maxInfraResultBytes = 32 << 10
