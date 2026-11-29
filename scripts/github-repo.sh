# GitHub の HTTPS、SCP 形式、SSH URL から owner/name を取り出す。
github_repo() {
    local origin repo
    origin=$(git remote get-url origin) || return 1
    case $origin in
        https://github.com/*) repo=${origin#https://github.com/} ;;
        git@github.com:*) repo=${origin#git@github.com:} ;;
        ssh://git@github.com/*) repo=${origin#ssh://git@github.com/} ;;
        *) return 1 ;;
    esac
    repo=${repo%.git}
    [[ $repo =~ ^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$ && ${repo#*/} != . && ${repo#*/} != .. ]] || return 1
    printf '%s\n' "$repo"
}
