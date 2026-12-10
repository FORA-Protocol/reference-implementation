# Sourced by the operator scripts that read agent registrations (the balance
# report, the funding sweep and the single-agent funding). Not runnable on its
# own. The registration line is written and read only here, so all three
# scripts agree on it.
#
# One line per registration: "<billing_ref> ns=<namespace> <tenant_id>", or
# "<billing_ref> null <tenant_id>" for a seat with no namespace. The ref is a
# UUID and the namespace holds no whitespace (the column's CHECK), so the line
# splits on spaces unambiguously, and the empty namespace reads as "ns=".

# registration_sql [condition]: the query for every registration, or for the
# ones the WHERE condition keeps.
# admin:cross_tenant: the operator reads every tenant's registrations on purpose.
registration_sql() {
    echo "SELECT r.billing_ref || ' ' || coalesce('ns=' || t.ledger_namespace, 'null') || ' ' || t.tenant_id FROM fora.agent_registrations r JOIN fora.tenants t USING (tenant_id)${1:+ WHERE $1} ORDER BY r.billing_ref;"
}

# registration_namespace <ref> <ns field> <tenant_id>: for a seat with a
# namespace, sets REG_NAMESPACE and returns 0; for a seat without one, returns
# 1. Any other field means the line is not a registration line, and the script
# stops with exit 2, so a malformed line never becomes a ref.
registration_namespace() {
    case "$2" in
        ns=*) REG_NAMESPACE="${2#ns=}" ;;
        null) return 1 ;;
        *)
            echo "unexpected line in the registration list: '$1 $2 $3'" >&2
            exit 2 ;;
    esac
}
