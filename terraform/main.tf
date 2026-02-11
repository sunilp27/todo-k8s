resource "helm_release" "todo_app" {
  name       = "todo-app"
  repository = ""                 # Empty because we are using a local chart
  chart      = "../todo-chart"    # Path to our local chart
  namespace  = "todo-terraform"   # Deploy to a new namespace to keep it separate
  create_namespace = true

  set {
    name  = "ingress.host"
    value = "terraform-todo.local"
  }

  # We can override values here, just like --set or -f values.yaml
  set {
    name  = "backend.replicaCount"
    value = "3" # Let's deploy 3 replicas to show Terraform control
  }

  set {
    name  = "secret.dbPassword"
    value = "terraformed-secret" # Show we can change secrets via code
  }
}
