import React from "react";
import { useLocation, useNavigate } from "react-router";
import Loading from "src/components/Loading";
import { useInfo } from "src/hooks/useInfo";
import { isHttpMode } from "src/utils/isHttpMode";

export function StartRedirect({ children }: React.PropsWithChildren) {
  const { data: info } = useInfo();
  const location = useLocation();
  const navigate = useNavigate();

  React.useEffect(() => {
    if (info?.nodeMigrationFileCreated) {
      // the hub is halted after creating a migration file and should not be
      // used anymore, so keep showing the migration success instructions
      navigate("/create-node-migration-file-success", { replace: true });
      return;
    }
    if (!info || (info.setupCompleted && !info.running)) {
      // if the user has an Alby Account connected but an invalid token,
      // they must re-authenticate before the hub can start, as the hub may
      // use VSS which requires the Alby Account.
      // In HTTP mode with the default OAuth client the user must be logged in
      // first, which happens once they enter their password on the start screen.
      // The desktop app and custom OAuth clients (e.g. Alby Cloud) do not
      // require this, so the user is redirected right away.
      if (
        info &&
        !info.albyAccountConnected &&
        info.albyUserIdentifier &&
        (!isHttpMode() || info.oauthRedirect || info.unlocked)
      ) {
        navigate("/alby/auth");
      }
      return;
    }

    navigate("/");
  }, [info, location, navigate]);

  if (!info) {
    return <Loading />;
  }

  return children;
}
