import { PageHeader } from "@/components/layout";
import { AccountBindings } from "@/features/dingtalk/account-bindings";

export default function ExternalAccountsPage() {
  return (
    <div className="page">
      <PageHeader title="外部账号" />
      <div className="max-w-[680px]">
        <AccountBindings />
      </div>
    </div>
  );
}
