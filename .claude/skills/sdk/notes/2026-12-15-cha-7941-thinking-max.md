The `thinking` enum has a new value, `max` (CHA-7941), in three places: `ModelOverwrites.thinking`, `SessionSettingsRequest.thinking` and `UpdateSessionRequest.thinking`. DeepSeek V4 takes it as its top reasoning effort. A model without `max` refuses it as it refuses any other effort it does not take.

Add `max` to each of these enums. An SDK with a closed enum type must accept the value, or a session read back with `thinking: max` fails to decode.
