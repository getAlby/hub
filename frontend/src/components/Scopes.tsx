import {
  ArrowDownUpIcon,
  BrickWallIcon,
  ChevronsUpDownIcon,
  LucideIcon,
  MoveDownIcon,
  SquarePenIcon,
} from "lucide-react";
import React from "react";
import { Button } from "src/components/ui/button";
import { Checkbox } from "src/components/ui/checkbox";
import { Label } from "src/components/ui/label";
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "src/components/ui/sheet";
import { cn } from "src/lib/utils";
import {
  DEFAULT_SCOPES,
  ISOLATED_SCOPES,
  READ_ONLY_SCOPES,
  Scope,
  WalletCapabilities,
  scopeDescriptions,
} from "src/types";

const scopeGroups = ["default", "read_only", "isolated", "custom"] as const;
type ScopeGroup = (typeof scopeGroups)[number];
type ScopeGroupIconMap = { [key in ScopeGroup]: LucideIcon };

const scopeGroupIconMap: ScopeGroupIconMap = {
  default: ArrowDownUpIcon,
  read_only: MoveDownIcon,
  isolated: BrickWallIcon,
  custom: SquarePenIcon,
};

const scopeGroupTitle: Record<ScopeGroup, string> = {
  default: "Default Access",
  read_only: "Read Only",
  isolated: "Isolated App",
  custom: "Custom",
};

const scopeGroupDescriptions: Record<ScopeGroup, string> = {
  default: "Send and receive payments",
  read_only: "Receive payments and view history",
  isolated: "Separate wallet with isolated balance",
  custom: "Define specific permissions",
};

interface ScopesProps {
  capabilities: WalletCapabilities;
  scopes: Scope[];
  isolated: boolean;
  onScopesChanged: (scopes: Scope[], isolated: boolean) => void;
}

const Scopes: React.FC<ScopesProps> = ({
  capabilities,
  scopes,
  isolated,
  onScopesChanged,
}) => {
  const [isSheetOpen, setSheetOpen] = React.useState(false);
  const defaultScopes: Scope[] = React.useMemo(() => {
    return capabilities.scopes.filter((scope) =>
      DEFAULT_SCOPES.includes(scope)
    );
  }, [capabilities.scopes]);

  const readOnlyScopes: Scope[] = React.useMemo(() => {
    return capabilities.scopes.filter((scope) =>
      READ_ONLY_SCOPES.includes(scope)
    );
  }, [capabilities.scopes]);

  const isolatedScopes: Scope[] = React.useMemo(() => {
    return capabilities.scopes.filter((scope) =>
      ISOLATED_SCOPES.includes(scope)
    );
  }, [capabilities.scopes]);

  const [scopeGroup, setScopeGroup] = React.useState<ScopeGroup>(() => {
    if (
      isolated &&
      scopes.length === isolatedScopes.length &&
      scopes.every((scope) => isolatedScopes.includes(scope))
    ) {
      return "isolated";
    }
    if (
      scopes.length === defaultScopes.length &&
      scopes.every((scope) => defaultScopes.includes(scope))
    ) {
      return "default";
    }
    if (
      scopes.length === readOnlyScopes.length &&
      readOnlyScopes.every((readOnlyScope) => scopes.includes(readOnlyScope))
    ) {
      return "read_only";
    }

    return "custom";
  });

  // superuser cannot be added to a connection, only kept or removed
  const [hadSuperuser] = React.useState(() => scopes.includes("superuser"));
  const customScopes: Scope[] = React.useMemo(() => {
    return hadSuperuser
      ? [...capabilities.scopes, "superuser"]
      : capabilities.scopes;
  }, [capabilities.scopes, hadSuperuser]);

  const handleScopeGroupChange = (scopeGroup: ScopeGroup) => {
    setScopeGroup(scopeGroup);
    switch (scopeGroup) {
      case "default":
        onScopesChanged(defaultScopes, false);
        break;
      case "read_only":
        onScopesChanged(readOnlyScopes, false);
        break;
      case "isolated":
        onScopesChanged(isolatedScopes, true);
        break;
      case "custom":
        // start from the current permissions, limited to the default scopes
        onScopesChanged(
          scopes.filter((scope) => defaultScopes.includes(scope)),
          isolated
        );
        break;
    }
  };

  const handleScopeChange = (scope: Scope) => {
    let newScopes = [...scopes];
    if (newScopes.includes(scope)) {
      newScopes = newScopes.filter((existing) => existing !== scope);
    } else {
      newScopes.push(scope);
    }

    onScopesChanged(newScopes, isolated);
  };

  const ActiveScopeGroupIcon = scopeGroupIconMap[scopeGroup];

  return (
    <>
      <Sheet open={isSheetOpen} onOpenChange={setSheetOpen}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>Choose wallet permissions</SheetTitle>
          </SheetHeader>
          <div className="flex flex-col gap-4 px-6">
            {scopeGroups.map((sg, index) => {
              const ScopeGroupIcon = scopeGroupIconMap[sg];
              return (
                <button
                  type="button"
                  key={index}
                  className={cn(
                    "flex gap-3 items-center rounded-lg border-2 cursor-pointer p-4",
                    scopeGroup == sg ? "border-primary" : "border-muted"
                  )}
                  onClick={() => {
                    if (sg !== scopeGroup) {
                      handleScopeGroupChange(sg);
                    }
                    setSheetOpen(false);
                  }}
                >
                  <ScopeGroupIcon className="shrink-0 size-5 text-muted-foreground" />
                  <div className="flex flex-col gap-0.5 text-left">
                    <p className="text-sm font-medium">{scopeGroupTitle[sg]}</p>
                    <span className="text-xs text-muted-foreground">
                      {scopeGroupDescriptions[sg]}
                    </span>
                  </div>
                </button>
              );
            })}
          </div>
          <SheetFooter>
            <Button type="submit">Save changes</Button>
            <SheetClose asChild>
              <Button variant="outline">Close</Button>
            </SheetClose>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <button
        type="button"
        className="flex items-center gap-2 rounded-lg border cursor-pointer p-4 w-full"
        onClick={() => {
          setSheetOpen(true);
        }}
      >
        <ActiveScopeGroupIcon className="shrink-0 size-5 text-muted-foreground" />
        <div className="flex flex-col gap-0.5 text-left">
          <p className="text-sm font-medium">{scopeGroupTitle[scopeGroup]}</p>
          <span className="text-xs text-muted-foreground">
            {scopeGroupDescriptions[scopeGroup]}
          </span>
        </div>
        <ChevronsUpDownIcon className="ml-auto shrink-0 size-4 text-muted-foreground" />
      </button>

      {scopeGroup == "custom" && (
        <div className="mb-2">
          <p className="font-medium text-sm mt-4">Isolation</p>
          <div className="flex items-center mt-2">
            <Checkbox
              id="isolated"
              className="mr-2"
              onCheckedChange={() => onScopesChanged(scopes, !isolated)}
              checked={isolated}
            />
            <Label htmlFor="isolated" className="cursor-pointer">
              Isolate this app's balance and transactions
            </Label>
          </div>
          <p className="font-medium text-sm mt-4">Authorize the app to:</p>
          <ul className="flex flex-col w-full mt-2">
            {customScopes.map((scope, index) => {
              return (
                <li
                  key={index}
                  className={cn(
                    "w-full",
                    scope == "pay_invoice" ? "order-last" : ""
                  )}
                >
                  <div className="flex items-center mb-2">
                    <Checkbox
                      id={scope}
                      className="mr-2"
                      onCheckedChange={() => handleScopeChange(scope)}
                      checked={scopes.includes(scope)}
                    />
                    <Label htmlFor={scope} className="cursor-pointer">
                      {scopeDescriptions[scope]}
                    </Label>
                  </div>
                </li>
              );
            })}
          </ul>
        </div>
      )}
    </>
  );
};

export default Scopes;
