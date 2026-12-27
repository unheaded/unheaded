{ lib, buildGo127Module }:

import ./go-service.nix { inherit lib buildGo127Module; } {
  pname = "dashboard-app";
  version = "0.1.0";
  command = "cmd/dashboard-backend";
  description = "Dashboard app for eBPF trace visualization";
}
