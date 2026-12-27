{ lib, buildGo127Module }:

import ./go-service.nix { inherit lib buildGo127Module; } {
  pname = "kanban-app";
  version = "0.1.0";
  command = "cmd/kanban-app";
  description = "Kanban board app for Unheaded meta moment";
}
