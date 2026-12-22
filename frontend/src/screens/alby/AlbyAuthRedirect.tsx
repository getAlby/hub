import React from "react";
import { Navigate, useLocation } from "react-router";
import AuthCodeForm from "src/components/AuthCodeForm";

import Loading from "src/components/Loading";
import { useAlbyAuthUrl } from "src/hooks/useAlbyAuthUrl";
import { useInfo } from "src/hooks/useInfo";

export default function AlbyAuthRedirect() {
  const { data: info } = useInfo();
  const { data: albyAuthUrl } = useAlbyAuthUrl();
  const location = useLocation();
  const queryParams = new URLSearchParams(location.search);
  const forceLogin = !!queryParams.get("force_login");
  const url =
    info && albyAuthUrl
      ? (() => {
          const _url = new URL(albyAuthUrl.url);
          if (forceLogin) {
            _url.searchParams.append("force_login", "true");
          }
          if (info.albyUserIdentifier) {
            _url.searchParams.append("identifier", info.albyUserIdentifier);
          }

          return _url.toString();
        })()
      : undefined;

  React.useEffect(() => {
    if (!info || !url) {
      return;
    }
    if (info.oauthRedirect) {
      window.location.href = url;
    }
  }, [info, url]);

  // once the hub is running, the user must be logged in before they can
  // connect their Alby Account by entering an authorization code.
  // This does not apply when using a custom OAuth client (e.g. Alby Cloud),
  // where the user is redirected to getalby.com instead.
  if (info?.running && !info.unlocked && !info.oauthRedirect) {
    return <Navigate to="/unlock" replace />;
  }

  return !info || info.oauthRedirect || !url ? (
    <>
      <title>Connect your Alby Account · Alby Hub</title>
      <Loading />
    </>
  ) : (
    <AuthCodeForm url={url} />
  );
}
