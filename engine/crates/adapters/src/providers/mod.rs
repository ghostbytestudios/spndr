mod anthropic;
mod gemini;
mod http;
mod json;
mod names;
mod openai;

use std::sync::atomic::AtomicBool;
use std::sync::Arc;

use switchyard_engine::{ChaosSettings, GenerateRequest, Provider, RetryableErr, StreamEvent};

pub use http::ModelAccess;

struct NeedsModel {
    label: String,
    has_default: bool,
    inner: Box<dyn Provider>,
}

impl Provider for NeedsModel {
    fn generate(
        &self,
        req: &GenerateRequest,
        chaos: &ChaosSettings,
    ) -> Result<Vec<StreamEvent>, RetryableErr> {
        if !self.has_default && req.model.trim().is_empty() {
            return Err(RetryableErr {
                message: format!(
                    "The provider \"{}\" has no default model. Write a model name in the node settings.",
                    self.label
                ),
                code: "no_model".into(),
                retryable: false,
            });
        }
        self.inner.generate(req, chaos)
    }
}

pub fn build(
    provider: &str,
    kind: &str,
    model: &str,
    access: ModelAccess,
    cancel: Arc<AtomicBool>,
) -> Result<Box<dyn Provider>, String> {
    if access.base_url.trim().is_empty() {
        return Err(format!("The provider \"{provider}\" has no base URL."));
    }
    let inner: Box<dyn Provider> = match kind {
        "anthropic" => Box::new(anthropic::AnthropicProvider::new(model, access, cancel)),
        "gemini" => Box::new(gemini::GeminiProvider::new(model, access, cancel)),
        "openai" => Box::new(openai::OpenaiProvider::new(provider, model, access, cancel)),
        other => {
            return Err(format!(
                "The provider \"{provider}\" has an unknown type \"{other}\"."
            ))
        }
    };
    Ok(Box::new(NeedsModel {
        label: provider.to_string(),
        has_default: !model.trim().is_empty(),
        inner,
    }))
}
