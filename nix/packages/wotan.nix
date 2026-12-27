{ lib, buildGo127Module }:

import ./go-service.nix { inherit lib buildGo127Module; } {
  pname = "wotan";
  version = "1.0.0";
  command = "services/wotan/cmd/wotan";
  description = "Wotan message bus for Unheaded infrastructure platform";
}
