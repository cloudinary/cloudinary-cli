package sign

import (
	"strings"
	"testing"
)

type kv struct {
	key   string
	value any
}

// sdkVectors were computed with the Cloudinary Python SDK 1.47.0 as
// api_sign_request(cleanup_params(params), secret, algorithm, version), for every case with
// both algorithms and both signature versions. The secrets are made up.
var sdkVectors = []struct {
	name    string
	params  []kv
	secret  string
	alg     Algorithm
	version int
	want    string
}{
	{"basic", []kv{{"public_id", "sample"}, {"timestamp", int64(1315060510)}}, "abcd", SHA1, 1, "c3470533147774275dd37996cc4d0e68fd03cd4f"},
	{"basic", []kv{{"public_id", "sample"}, {"timestamp", int64(1315060510)}}, "abcd", SHA1, 2, "c3470533147774275dd37996cc4d0e68fd03cd4f"},
	{"basic", []kv{{"public_id", "sample"}, {"timestamp", int64(1315060510)}}, "abcd", SHA256, 1, "0d4fe14b2b4a3f68a97ccc5097c43908b623d24293c296826a9390c14d891509"},
	{"basic", []kv{{"public_id", "sample"}, {"timestamp", int64(1315060510)}}, "abcd", SHA256, 2, "0d4fe14b2b4a3f68a97ccc5097c43908b623d24293c296826a9390c14d891509"},
	{"eager pipe", []kv{{"timestamp", int64(1315060510)}, {"public_id", "sample"}, {"eager", "c_scale,w_2.0|e_sepia"}}, "abcd", SHA1, 1, "10ef245ce37ccdeb26516ab22da49342357a937b"},
	{"eager pipe", []kv{{"timestamp", int64(1315060510)}, {"public_id", "sample"}, {"eager", "c_scale,w_2.0|e_sepia"}}, "abcd", SHA1, 2, "10ef245ce37ccdeb26516ab22da49342357a937b"},
	{"eager pipe", []kv{{"timestamp", int64(1315060510)}, {"public_id", "sample"}, {"eager", "c_scale,w_2.0|e_sepia"}}, "abcd", SHA256, 1, "8433587bd3a5d4a95cf697273dbbb155df99254c4749d287a344b5fa5af550f9"},
	{"eager pipe", []kv{{"timestamp", int64(1315060510)}, {"public_id", "sample"}, {"eager", "c_scale,w_2.0|e_sepia"}}, "abcd", SHA256, 2, "8433587bd3a5d4a95cf697273dbbb155df99254c4749d287a344b5fa5af550f9"},
	{"ampersand", []kv{{"timestamp", int64(1315060510)}, {"public_id", "a&b"}, {"tags", "x&y"}}, "abcd", SHA1, 1, "9596f7c7c17f2e23940c44a96d5322c6ade55c0b"},
	{"ampersand", []kv{{"timestamp", int64(1315060510)}, {"public_id", "a&b"}, {"tags", "x&y"}}, "abcd", SHA1, 2, "cbbafb2ec899a32e2cd42e20e27f16cd7bcbef34"},
	{"ampersand", []kv{{"timestamp", int64(1315060510)}, {"public_id", "a&b"}, {"tags", "x&y"}}, "abcd", SHA256, 1, "46bdddc8109c8f63df298c2e71244eb246bde21c2f3352c49aaa9a2ab81c70a9"},
	{"ampersand", []kv{{"timestamp", int64(1315060510)}, {"public_id", "a&b"}, {"tags", "x&y"}}, "abcd", SHA256, 2, "14da838c4c65e11c5998d406ee39d241d38399c6ca5025d862b51f510f905f36"},
	{"ampersand in key", []kv{{"a&b", "c"}, {"timestamp", int64(1)}}, "abcd", SHA1, 1, "58e33bbdb52bde9fe25ad34270147dd70d1e8b67"},
	{"ampersand in key", []kv{{"a&b", "c"}, {"timestamp", int64(1)}}, "abcd", SHA1, 2, "5d692647e41a794e0c598db3c119d284fd77c2a0"},
	{"ampersand in key", []kv{{"a&b", "c"}, {"timestamp", int64(1)}}, "abcd", SHA256, 1, "34aebf0234793f6b9d8505b3fc004672bc0bde549aedf83d26c8764f1ba61f00"},
	{"ampersand in key", []kv{{"a&b", "c"}, {"timestamp", int64(1)}}, "abcd", SHA256, 2, "224e31d2380a5c266140cab53119f9e8da310287d105e539a00f3729ee06f9cd"},
	{"equals", []kv{{"context", "alt=A b|caption=x=y"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "d193f534ba16d13a372c879dd89afe4d14eba514"},
	{"equals", []kv{{"context", "alt=A b|caption=x=y"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "d193f534ba16d13a372c879dd89afe4d14eba514"},
	{"equals", []kv{{"context", "alt=A b|caption=x=y"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "b0d759935b1f1fcdc8621623e39bc66724163f3bd898eb61f7a1aac209476234"},
	{"equals", []kv{{"context", "alt=A b|caption=x=y"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "b0d759935b1f1fcdc8621623e39bc66724163f3bd898eb61f7a1aac209476234"},
	{"unicode", []kv{{"public_id", "café/ñandú"}, {"display_name", "日本語"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "54e7c54efae2c94687215af2e20644ab2df2430d"},
	{"unicode", []kv{{"public_id", "café/ñandú"}, {"display_name", "日本語"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "54e7c54efae2c94687215af2e20644ab2df2430d"},
	{"unicode", []kv{{"public_id", "café/ñandú"}, {"display_name", "日本語"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "baa24b825d07fc0cd38087a8eec0b5a4571f426f07aed68ada03fd1849180bc0"},
	{"unicode", []kv{{"public_id", "café/ñandú"}, {"display_name", "日本語"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "baa24b825d07fc0cd38087a8eec0b5a4571f426f07aed68ada03fd1849180bc0"},
	{"emoji", []kv{{"public_id", "😀"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "73b4766361f092024ecac34aa559c2a7a605d5fb"},
	{"emoji", []kv{{"public_id", "😀"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "73b4766361f092024ecac34aa559c2a7a605d5fb"},
	{"emoji", []kv{{"public_id", "😀"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "b4f85cf67bf0d0e28aebe3591d5444b6ca3615200ab092f6a9472e9fdf4942f5"},
	{"emoji", []kv{{"public_id", "😀"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "b4f85cf67bf0d0e28aebe3591d5444b6ca3615200ab092f6a9472e9fdf4942f5"},
	{"list", []kv{{"tags", []string{"a", "b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "222944ca9109ac2ca41a15c3178f09fb06145281"},
	{"list", []kv{{"tags", []string{"a", "b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "222944ca9109ac2ca41a15c3178f09fb06145281"},
	{"list", []kv{{"tags", []string{"a", "b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "3279773f6c05921cf205d30aa824ee2c5f3e53193e909d4456ea093c5c4b6f36"},
	{"list", []kv{{"tags", []string{"a", "b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "3279773f6c05921cf205d30aa824ee2c5f3e53193e909d4456ea093c5c4b6f36"},
	{"list with amp", []kv{{"tags", []string{"a&b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "f3ab26a6f0e47322bb4dc3324efc5fa76eeff5b0"},
	{"list with amp", []kv{{"tags", []string{"a&b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "b7d33166b8fb6f16fea37abb2deadd7e2cbefaa2"},
	{"list with amp", []kv{{"tags", []string{"a&b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "a6676a31efb1c0ba2a67170dafc523b4d5e5e70e86a55877bfb6b0c0a2d06970"},
	{"list with amp", []kv{{"tags", []string{"a&b", "c"}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "f0814edcc899a989106b5477368311cca20b70b2aeb458590fa71ed701c97957"},
	{"list of empty", []kv{{"tags", []string{""}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "ae2f81217837468e8fe5eb436f879c9128d2704e"},
	{"list of empty", []kv{{"tags", []string{""}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "ae2f81217837468e8fe5eb436f879c9128d2704e"},
	{"list of empty", []kv{{"tags", []string{""}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "697946de9dba45d9c44b78887a435906575c4f03a397d453daf858586fbb54ec"},
	{"list of empty", []kv{{"tags", []string{""}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "697946de9dba45d9c44b78887a435906575c4f03a397d453daf858586fbb54ec"},
	{"empty list", []kv{{"tags", []string{}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "565e337b7f63b66286d82fccb51ae468584c7d5d"},
	{"empty list", []kv{{"tags", []string{}}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "565e337b7f63b66286d82fccb51ae468584c7d5d"},
	{"empty list", []kv{{"tags", []string{}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "29886ed878035abc09e29f7e8ce19b01d9f3caa3ad0851d5d5c2aaa5ab812369"},
	{"empty list", []kv{{"tags", []string{}}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "29886ed878035abc09e29f7e8ce19b01d9f3caa3ad0851d5d5c2aaa5ab812369"},
	{"bool true", []kv{{"overwrite", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "48602fbe6988e9eb901faa32d038924155801091"},
	{"bool true", []kv{{"overwrite", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "48602fbe6988e9eb901faa32d038924155801091"},
	{"bool true", []kv{{"overwrite", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "9095a50c357f0a3b78a4e65a10a6de1229a3d3311f2de2e57f693a4e74165ea0"},
	{"bool true", []kv{{"overwrite", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "9095a50c357f0a3b78a4e65a10a6de1229a3d3311f2de2e57f693a4e74165ea0"},
	{"bool false", []kv{{"overwrite", false}, {"unique_filename", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "e143f67d52ba14e57049dda4774eef4a4fd47b8f"},
	{"bool false", []kv{{"overwrite", false}, {"unique_filename", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "e143f67d52ba14e57049dda4774eef4a4fd47b8f"},
	{"bool false", []kv{{"overwrite", false}, {"unique_filename", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "aebb59e2ab618147d197136ee4f2b478ce1ca896cbf59ed485573a59efa32f0c"},
	{"bool false", []kv{{"overwrite", false}, {"unique_filename", true}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "aebb59e2ab618147d197136ee4f2b478ce1ca896cbf59ed485573a59efa32f0c"},
	{"empty string", []kv{{"folder", ""}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "84b5780ad42bd0a0487d4da1747f5100adc73625"},
	{"empty string", []kv{{"folder", ""}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "84b5780ad42bd0a0487d4da1747f5100adc73625"},
	{"empty string", []kv{{"folder", ""}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "8c9acff9d56cadf5dc6526d276a6c2eeb2a2d5df3886aa4beb9f015cc081722a"},
	{"empty string", []kv{{"folder", ""}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "8c9acff9d56cadf5dc6526d276a6c2eeb2a2d5df3886aa4beb9f015cc081722a"},
	{"none", []kv{{"folder", nil}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "84b5780ad42bd0a0487d4da1747f5100adc73625"},
	{"none", []kv{{"folder", nil}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "84b5780ad42bd0a0487d4da1747f5100adc73625"},
	{"none", []kv{{"folder", nil}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "8c9acff9d56cadf5dc6526d276a6c2eeb2a2d5df3886aa4beb9f015cc081722a"},
	{"none", []kv{{"folder", nil}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "8c9acff9d56cadf5dc6526d276a6c2eeb2a2d5df3886aa4beb9f015cc081722a"},
	{"zero int", []kv{{"quality", int64(0)}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "84b5780ad42bd0a0487d4da1747f5100adc73625"},
	{"zero int", []kv{{"quality", int64(0)}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "84b5780ad42bd0a0487d4da1747f5100adc73625"},
	{"zero int", []kv{{"quality", int64(0)}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "8c9acff9d56cadf5dc6526d276a6c2eeb2a2d5df3886aa4beb9f015cc081722a"},
	{"zero int", []kv{{"quality", int64(0)}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "8c9acff9d56cadf5dc6526d276a6c2eeb2a2d5df3886aa4beb9f015cc081722a"},
	{"zero string", []kv{{"quality", "0"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "474d0854d25ab340f456b103be1b82f138af216e"},
	{"zero string", []kv{{"quality", "0"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "474d0854d25ab340f456b103be1b82f138af216e"},
	{"zero string", []kv{{"quality", "0"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "53916ce3930fe88c0083a59111145104cecd34ac239a1b31b0a1f747305336cf"},
	{"zero string", []kv{{"quality", "0"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "53916ce3930fe88c0083a59111145104cecd34ac239a1b31b0a1f747305336cf"},
	{"float", []kv{{"ratio", float64(1.5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "571b8cea4be08709aabddd9070af24bdd2b70e4d"},
	{"float", []kv{{"ratio", float64(1.5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "571b8cea4be08709aabddd9070af24bdd2b70e4d"},
	{"float", []kv{{"ratio", float64(1.5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "efafd351b6c5f050240c50a8b2410d5813593728a44237d93dd2955ec3a65828"},
	{"float", []kv{{"ratio", float64(1.5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "efafd351b6c5f050240c50a8b2410d5813593728a44237d93dd2955ec3a65828"},
	{"float whole", []kv{{"ratio", float64(2.0)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "7ccae1ce8135f35fd7453f1846cb9888e34f65e6"},
	{"float whole", []kv{{"ratio", float64(2.0)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "7ccae1ce8135f35fd7453f1846cb9888e34f65e6"},
	{"float whole", []kv{{"ratio", float64(2.0)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "1e7bd9b00ef4d8460ac6b3e7dad4761c119e330563eb1e17eb37f0172e35d59a"},
	{"float whole", []kv{{"ratio", float64(2.0)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "1e7bd9b00ef4d8460ac6b3e7dad4761c119e330563eb1e17eb37f0172e35d59a"},
	{"float small", []kv{{"ratio", float64(1e-05)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "08a7b64ca748fca1ed13e977aaf8937ab73ab4dc"},
	{"float small", []kv{{"ratio", float64(1e-05)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "08a7b64ca748fca1ed13e977aaf8937ab73ab4dc"},
	{"float small", []kv{{"ratio", float64(1e-05)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "a1e6748f38df681e2854264210f99c7943f35ccf986109d25e43089128cbbeaa"},
	{"float small", []kv{{"ratio", float64(1e-05)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "a1e6748f38df681e2854264210f99c7943f35ccf986109d25e43089128cbbeaa"},
	{"float big", []kv{{"ratio", float64(1e+16)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "4cafabc8bfe59b4e272ef650eb1bba4c906cb9d0"},
	{"float big", []kv{{"ratio", float64(1e+16)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "4cafabc8bfe59b4e272ef650eb1bba4c906cb9d0"},
	{"float big", []kv{{"ratio", float64(1e+16)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "f920a00020228db4cec683dc489371d3a4fad4db294b738118e736eafd28cca0"},
	{"float big", []kv{{"ratio", float64(1e+16)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "f920a00020228db4cec683dc489371d3a4fad4db294b738118e736eafd28cca0"},
	{"negative int", []kv{{"x", int64(-5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "2fc82e75aaa966792093cb9263592540bbf0b6b8"},
	{"negative int", []kv{{"x", int64(-5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "2fc82e75aaa966792093cb9263592540bbf0b6b8"},
	{"negative int", []kv{{"x", int64(-5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "1c32095fb352992bc9051568d84225918b846d48ed218f790e5518ba15873e03"},
	{"negative int", []kv{{"x", int64(-5)}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "1c32095fb352992bc9051568d84225918b846d48ed218f790e5518ba15873e03"},
	{"unknown param", []kv{{"my_unknown_param", "v"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "59108d5674da83bf6afb26981c5fcc50102eb84b"},
	{"unknown param", []kv{{"my_unknown_param", "v"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "59108d5674da83bf6afb26981c5fcc50102eb84b"},
	{"unknown param", []kv{{"my_unknown_param", "v"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "8090492cc249fc4d5801a10c72d306c3e9b73bb5ed81977eda15e5abead8fda4"},
	{"unknown param", []kv{{"my_unknown_param", "v"}, {"public_id", "x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "8090492cc249fc4d5801a10c72d306c3e9b73bb5ed81977eda15e5abead8fda4"},
	{"sort prefix", []kv{{"a", "1"}, {"a_b", "2"}, {"ab", "3"}, {"timestamp", int64(1)}}, "abcd", SHA1, 1, "4791c70147848aa227f4dc1c7feb73183b8dd933"},
	{"sort prefix", []kv{{"a", "1"}, {"a_b", "2"}, {"ab", "3"}, {"timestamp", int64(1)}}, "abcd", SHA1, 2, "4791c70147848aa227f4dc1c7feb73183b8dd933"},
	{"sort prefix", []kv{{"a", "1"}, {"a_b", "2"}, {"ab", "3"}, {"timestamp", int64(1)}}, "abcd", SHA256, 1, "df3762842a37352f767771a6b41dd7d9a58e7bd4b921fed9456e4c7a98bba9e2"},
	{"sort prefix", []kv{{"a", "1"}, {"a_b", "2"}, {"ab", "3"}, {"timestamp", int64(1)}}, "abcd", SHA256, 2, "df3762842a37352f767771a6b41dd7d9a58e7bd4b921fed9456e4c7a98bba9e2"},
	{"sort by pair", []kv{{"tag", "z"}, {"tags", "a"}, {"tag_x", "m"}}, "abcd", SHA1, 1, "b2f7b8e7003d9b5d79a413f4caa8402b479483e5"},
	{"sort by pair", []kv{{"tag", "z"}, {"tags", "a"}, {"tag_x", "m"}}, "abcd", SHA1, 2, "b2f7b8e7003d9b5d79a413f4caa8402b479483e5"},
	{"sort by pair", []kv{{"tag", "z"}, {"tags", "a"}, {"tag_x", "m"}}, "abcd", SHA256, 1, "a284aee4396c13c6ebc7d84c0b540536c171e87e4b98a886588376f39b500544"},
	{"sort by pair", []kv{{"tag", "z"}, {"tags", "a"}, {"tag_x", "m"}}, "abcd", SHA256, 2, "a284aee4396c13c6ebc7d84c0b540536c171e87e4b98a886588376f39b500544"},
	{"secret special", []kv{{"public_id", "x"}, {"timestamp", int64(1700000000)}}, "s3cr3t-&=|é", SHA1, 1, "e3c885f47ab4523e9d85bfdc6368ddc3c2b62439"},
	{"secret special", []kv{{"public_id", "x"}, {"timestamp", int64(1700000000)}}, "s3cr3t-&=|é", SHA1, 2, "e3c885f47ab4523e9d85bfdc6368ddc3c2b62439"},
	{"secret special", []kv{{"public_id", "x"}, {"timestamp", int64(1700000000)}}, "s3cr3t-&=|é", SHA256, 1, "1d42b7d2b8a6e6fb080a397cbe3abd9e0b26814e4b7e6b1120f4b9fe732cb45f"},
	{"secret special", []kv{{"public_id", "x"}, {"timestamp", int64(1700000000)}}, "s3cr3t-&=|é", SHA256, 2, "1d42b7d2b8a6e6fb080a397cbe3abd9e0b26814e4b7e6b1120f4b9fe732cb45f"},
	{"only timestamp", []kv{{"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "565e337b7f63b66286d82fccb51ae468584c7d5d"},
	{"only timestamp", []kv{{"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "565e337b7f63b66286d82fccb51ae468584c7d5d"},
	{"only timestamp", []kv{{"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "29886ed878035abc09e29f7e8ce19b01d9f3caa3ad0851d5d5c2aaa5ab812369"},
	{"only timestamp", []kv{{"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "29886ed878035abc09e29f7e8ce19b01d9f3caa3ad0851d5d5c2aaa5ab812369"},
	{"no params", []kv{}, "abcd", SHA1, 1, "81fe8bfe87576c3ecb22426f8e57847382917acf"},
	{"no params", []kv{}, "abcd", SHA1, 2, "81fe8bfe87576c3ecb22426f8e57847382917acf"},
	{"no params", []kv{}, "abcd", SHA256, 1, "88d4266fd4e6338d13b845fcf289579d209c897823b9217da3e161936f031589"},
	{"no params", []kv{}, "abcd", SHA256, 2, "88d4266fd4e6338d13b845fcf289579d209c897823b9217da3e161936f031589"},
	{"json value", []kv{{"metadata", "{\"k\":\"v&w\"}"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "0ac4b48c4b8930543cabda4e8effed1184bb8f01"},
	{"json value", []kv{{"metadata", "{\"k\":\"v&w\"}"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "20b407ae9921a498f93d80f648abdd8c8128bf3c"},
	{"json value", []kv{{"metadata", "{\"k\":\"v&w\"}"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "9f22a0019c3eba5692c0e46c9ac6021e77e5853d7f7b8a17df99dcfae57cd363"},
	{"json value", []kv{{"metadata", "{\"k\":\"v&w\"}"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "cddd9ec88ab635e2ecc7018db8a45a56377be6b84eb3eccbbf788fa03e19c6ee"},
	{"spaces and plus", []kv{{"public_id", "a b+c"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "2ff6326448824b40fe27738891187dc5dd340f17"},
	{"spaces and plus", []kv{{"public_id", "a b+c"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "2ff6326448824b40fe27738891187dc5dd340f17"},
	{"spaces and plus", []kv{{"public_id", "a b+c"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "e32a56ddc7830136cf48f169ce0d060679d81e99c50604a5fd118f5fa3be0dd9"},
	{"spaces and plus", []kv{{"public_id", "a b+c"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "e32a56ddc7830136cf48f169ce0d060679d81e99c50604a5fd118f5fa3be0dd9"},
	{"percent", []kv{{"public_id", "100%26x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "a3126d94ed72dd8c85cb25c30a91084f18c2e1b4"},
	{"percent", []kv{{"public_id", "100%26x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "a3126d94ed72dd8c85cb25c30a91084f18c2e1b4"},
	{"percent", []kv{{"public_id", "100%26x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "f3309ee70fbee5b6f67c16919a9892051956d34558408503c31c3dbba8aa42d5"},
	{"percent", []kv{{"public_id", "100%26x"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "f3309ee70fbee5b6f67c16919a9892051956d34558408503c31c3dbba8aa42d5"},
	{"newline", []kv{{"context", "a\nb"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 1, "f2b87dac58430b84be5e7cf65fab4489c8f5318a"},
	{"newline", []kv{{"context", "a\nb"}, {"timestamp", int64(1700000000)}}, "abcd", SHA1, 2, "f2b87dac58430b84be5e7cf65fab4489c8f5318a"},
	{"newline", []kv{{"context", "a\nb"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 1, "f47274838d57783e7c215ef0d98da0b871a66c242a8b57c05634247702d87cf5"},
	{"newline", []kv{{"context", "a\nb"}, {"timestamp", int64(1700000000)}}, "abcd", SHA256, 2, "f47274838d57783e7c215ef0d98da0b871a66c242a8b57c05634247702d87cf5"},
}

func serializeAll(t *testing.T, in []kv) []Param {
	t.Helper()
	var out []Param
	for _, p := range in {
		if v, ok := Serialize(p.value); ok {
			out = append(out, Param{Key: p.key, Value: v})
		}
	}
	return out
}

func TestSignMatchesPythonSDK(t *testing.T) {
	t.Parallel()
	if len(sdkVectors) < 30 {
		t.Fatalf("only %d vectors", len(sdkVectors))
	}
	for _, v := range sdkVectors {
		got := Sign(serializeAll(t, v.params), v.secret, v.alg, v.version)
		if got != v.want {
			t.Errorf("%s (%s, v%d): got %s, want %s; string to sign %q",
				v.name, v.alg, v.version, got, v.want, StringToSign(serializeAll(t, v.params), v.version))
		}
	}
}

func TestStringToSign(t *testing.T) {
	t.Parallel()
	params := []Param{{"timestamp", "1"}, {"b", "x&y"}, {"a", "1"}}
	if got, want := StringToSign(params, 2), "a=1&b=x%26y&timestamp=1"; got != want {
		t.Errorf("v2 = %q, want %q", got, want)
	}
	if got, want := StringToSign(params, 1), "a=1&b=x&y&timestamp=1"; got != want {
		t.Errorf("v1 = %q, want %q", got, want)
	}
	if got := StringToSign(nil, 2); got != "" {
		t.Errorf("empty = %q", got)
	}
}

func TestSerialize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in     any
		want   string
		wantOK bool
	}{
		{nil, "", false},
		{"", "", false},
		{"x", "x", true},
		{"0", "0", true},
		{true, "1", true},
		{false, "0", true},
		{0, "0", false},
		{int64(0), "0", false},
		{uint8(0), "0", false},
		{42, "42", true},
		{-7, "-7", true},
		{uint64(18446744073709551615), "18446744073709551615", true},
		{0.0, "0.0", false},
		{1.5, "1.5", true},
		{2.0, "2.0", true},
		{float32(0.5), "0.5", true},
		{1e16, "1e+16", true},
		{1e15, "1000000000000000.0", true},
		{0.0001, "0.0001", true},
		{0.00001, "1e-05", true},
		{[]string{}, "", false},
		{[]string{""}, "", true},
		{[]string{"a", "b"}, "a,b", true},
		{map[string]string{"a": "b"}, "", false},
	}
	for _, tt := range tests {
		got, ok := Serialize(tt.in)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("Serialize(%#v) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestPythonFloat(t *testing.T) {
	t.Parallel()
	for in, want := range map[float64]string{
		1: "1.0", -1: "-1.0", 0.1: "0.1", 123.456: "123.456", 1e-4: "0.0001", 1e-5: "1e-05",
		1.5e300: "1.5e+300", 9999999999999998: "9999999999999998.0", 1e16: "1e+16",
	} {
		if got := PythonFloat(in); got != want {
			t.Errorf("PythonFloat(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestParseAlgorithm(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]struct {
		alg Algorithm
		ok  bool
	}{
		"": {SHA1, true}, "sha1": {SHA1, true}, "SHA256": {SHA256, true}, " sha256 ": {SHA256, true},
		"md5": {SHA1, false},
	} {
		alg, ok := ParseAlgorithm(in)
		if alg != want.alg || ok != want.ok {
			t.Errorf("ParseAlgorithm(%q) = %s, %v", in, alg, ok)
		}
	}
}

func TestSignDigestLengths(t *testing.T) {
	t.Parallel()
	p := []Param{{"timestamp", "1"}}
	if got := Sign(p, "secret", SHA1, 2); len(got) != 40 || strings.ToLower(got) != got {
		t.Errorf("sha1 signature %q", got)
	}
	if got := Sign(p, "secret", SHA256, 2); len(got) != 64 {
		t.Errorf("sha256 signature %q", got)
	}
	if Sign(p, "secret", Algorithm("bogus"), 2) != Sign(p, "secret", SHA1, 2) {
		t.Error("unknown algorithm should sign with SHA-1")
	}
}
