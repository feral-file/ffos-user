#pragma once
#include <string>
#include <string_view>

namespace ff {
// Lowercase hex SHA-256 (FIPS 180-4). The core links no crypto library, and a
// playlist digest must be the same value controld computes over the same
// bytes, so this is the plain standard function with no keying or truncation.
std::string sha256_hex(std::string_view bytes);
}
