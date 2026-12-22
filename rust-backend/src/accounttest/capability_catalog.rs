use std::collections::HashMap;
use std::sync::LazyLock;

use super::capability_types::{CapabilityCatalog, CapabilityCatalogCase};

const CATALOG_JSON: &str = include_str!("capability_catalog.json");

struct CatalogState {
    catalog: CapabilityCatalog,
    by_id: HashMap<String, CapabilityCatalogCase>,
}

static CATALOG: LazyLock<Result<CatalogState, String>> = LazyLock::new(|| {
    let catalog: CapabilityCatalog =
        serde_json::from_str(CATALOG_JSON).map_err(|error| error.to_string())?;
    let by_id = catalog
        .cases
        .iter()
        .cloned()
        .map(|entry| (entry.id.clone(), entry))
        .collect();
    Ok(CatalogState { catalog, by_id })
});

pub fn catalog() -> Result<&'static CapabilityCatalog, String> {
    CATALOG
        .as_ref()
        .map(|state| &state.catalog)
        .map_err(Clone::clone)
}

pub fn case_by_id(id: &str) -> Option<CapabilityCatalogCase> {
    CATALOG
        .as_ref()
        .ok()
        .and_then(|state| state.by_id.get(id).cloned())
}

pub fn is_manual_case(entry: &CapabilityCatalogCase) -> bool {
    entry.grader == "manual" || entry.rules.is_empty()
}
