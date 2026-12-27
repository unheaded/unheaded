{ lib, buildGo127Module }:

import ./go-service.nix { inherit lib buildGo127Module; } {
  pname = "timeguru";
  version = "0.1.0";
  command = "services/timeguru/cmd/timeguru";
  description = "Timeline tracking service for Unheaded";
}
