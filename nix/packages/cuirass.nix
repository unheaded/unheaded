{ lib, buildGo127Module }:

import ./go-service.nix { inherit lib buildGo127Module; } {
  pname = "cuirass";
  version = "0.1.0";
  # Cuirass is the armour-name of the control plane; the program is
  # unheaded-daemon, the one the Dockerfile's `cuirass` stage installs.
  command = "cmd/unheaded-daemon";
  description = "Control plane for Unheaded container orchestration";
}
