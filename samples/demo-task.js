const rawArg = process.argv[2];

async function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function main() {
  let config = {};

  if (rawArg) {
    try {
      config = JSON.parse(rawArg);
    } catch (error) {
      console.error("Invalid JSON arg:", error.message);
      process.exit(1);
    }
  }

  const keyword = config.keyword || "demo";
  const pages = Number(config.pages || 5);
  const delay = Number(config.delay || 1000);

  console.log("task started", { keyword, pages, delay });
  for (let i = 1; i <= pages; i += 1) {
    console.log(`processing page ${i}/${pages} for ${keyword}`);
    await sleep(delay);
  }
  console.log("task finished");
}

main().catch((error) => {
  console.error(error);
  process.exit(1);
});
